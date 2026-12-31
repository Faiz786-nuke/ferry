package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type cartItem struct {
	ProductID int64   `json:"productId"`
	Name      string  `json:"name"`
	Quantity  int     `json:"quantity"`
	Sum       float64 `json:"sum"`
}

func (a *app) cart(r *request) error {
	rows, err := a.db.Query(r.Context(), `SELECT c.product_id, c.quantity, p.name, p.price::text FROM cart_items c JOIN products p ON p.id = c.product_id
		WHERE c.user_id = $1 AND NOT p.archived ORDER BY c.product_id`, r.user.id)
	if err != nil {
		return err
	}
	total := 0.0
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (i cartItem, err error) {
		var price string
		if err = row.Scan(&i.ProductID, &i.Quantity, &i.Name, &price); err != nil {
			return i, err
		}
		c, err := cents(price)
		i.Sum = float64(c*float64(i.Quantity)) / 100
		total += i.Sum
		return i, err
	})
	if err != nil {
		return err
	}
	r.send(http.StatusOK, map[string]any{"items": items, "total": round(float64(total*100)) / 100})
	return nil
}

func (a *app) showCart(r *request) error { return a.cart(r) }

func (a *app) putCartItem(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	b, err := check(r.parsed, field{name: "quantity", rule: isWhole(1, 99), required: true})
	if err != nil {
		return err
	}
	t, err := a.db.Exec(r.Context(), `INSERT INTO cart_items (user_id, product_id, quantity) SELECT $1, id, $3 FROM products WHERE id = $2 AND NOT archived
		ON CONFLICT (user_id, product_id) DO UPDATE SET quantity = excluded.quantity`, r.user.id, r.id, int64(b["quantity"].(float64)))
	if err != nil {
		return err
	}
	if t.RowsAffected() == 0 {
		return errNotFound
	}
	return a.cart(r)
}

func (a *app) deleteCartItem(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	if _, err := a.db.Exec(r.Context(), "DELETE FROM cart_items WHERE user_id = $1 AND product_id = $2", r.user.id, r.id); err != nil {
		return err
	}
	return a.cart(r)
}

type order struct {
	ID        int64       `json:"id"`
	Status    string      `json:"status"`
	Total     string      `json:"total"`
	CreatedAt stamp       `json:"createdAt"`
	Items     []orderItem `json:"items,omitempty"`
}

type orderItem struct {
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
	Price     string `json:"price"`
}

const orderCols = "id, status, total::text, created_at"

func scanOrder(row pgx.Row) (o order, err error) {
	var created time.Time
	err = row.Scan(&o.ID, &o.Status, &o.Total, &created)
	o.CreatedAt = stamp(created)
	return o, err
}

type line struct {
	id, stock int64
	name      string
	price     string
	quantity  int64
}

func (a *app) createOrder(r *request) error {
	var o order
	err := pgx.BeginFunc(r.Context(), a.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `SELECT p.id, p.name, p.price::text, p.stock, c.quantity FROM cart_items c JOIN products p ON p.id = c.product_id
			WHERE c.user_id = $1 AND NOT p.archived ORDER BY p.id FOR UPDATE`, r.user.id)
		if err != nil {
			return err
		}
		lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (l line, err error) {
			return l, row.Scan(&l.id, &l.name, &l.price, &l.stock, &l.quantity)
		})
		if err != nil {
			return err
		}
		if len(lines) == 0 {
			return problem{status: http.StatusBadRequest, message: "the cart is empty"}
		}
		var short fields
		total := int64(0)
		for _, l := range lines {
			if l.stock < l.quantity {
				short = append(short, struct{ name, text string }{fmt.Sprint(l.id), fmt.Sprintf("%s: %d left", l.name, l.stock)})
			}
			c, err := cents(l.price)
			if err != nil {
				return err
			}
			total += int64(c) * l.quantity
		}
		if len(short) > 0 {
			return problem{http.StatusConflict, "not enough in stock", short}
		}
		if o, err = scanOrder(tx.QueryRow(r.Context(), "INSERT INTO orders (user_id, total) VALUES ($1, $2) RETURNING "+orderCols,
			r.user.id, fmt.Sprintf("%d.%02d", total/100, total%100))); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.Exec(r.Context(), "INSERT INTO order_items (order_id, product_id, quantity, price) VALUES ($1, $2, $3, $4)", o.ID, l.id, l.quantity, l.price); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(), "UPDATE products SET stock = stock - $2 WHERE id = $1", l.id, l.quantity); err != nil {
				return err
			}
		}
		_, err = tx.Exec(r.Context(), "DELETE FROM cart_items WHERE user_id = $1", r.user.id)
		return err
	})
	if err != nil {
		return err
	}
	r.w.Header().Set("Location", fmt.Sprintf("/orders/%d", o.ID))
	r.send(http.StatusCreated, o)
	return nil
}

func (a *app) listOrders(r *request) error {
	rows, err := a.db.Query(r.Context(), "SELECT "+orderCols+" FROM orders WHERE user_id = $1 ORDER BY id DESC LIMIT 100", r.user.id)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (order, error) { return scanOrder(row) })
	if err != nil {
		return err
	}
	r.send(http.StatusOK, map[string]any{"orders": list})
	return nil
}

const own = " FROM orders WHERE id = $1 AND (user_id = $2 OR $3)"

func (a *app) getOrder(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	o, err := scanOrder(a.db.QueryRow(r.Context(), "SELECT "+orderCols+own, r.id, r.user.id, r.user.role == "admin"))
	if err != nil {
		return missing(err)
	}
	rows, err := a.db.Query(r.Context(), "SELECT product_id::text, quantity, price::text FROM order_items WHERE order_id = $1 ORDER BY order_items.product_id", o.ID)
	if err != nil {
		return err
	}
	o.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (i orderItem, err error) {
		return i, row.Scan(&i.ProductID, &i.Quantity, &i.Price)
	})
	if err != nil {
		return err
	}
	r.send(http.StatusOK, o)
	return nil
}

func (a *app) cancelOrder(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	var o order
	err := pgx.BeginFunc(r.Context(), a.db, func(tx pgx.Tx) error {
		var err error
		if o, err = scanOrder(tx.QueryRow(r.Context(), "SELECT "+orderCols+own+" FOR UPDATE", r.id, r.user.id, r.user.role == "admin")); err != nil {
			return missing(err)
		}
		if o.Status != "placed" {
			return problem{status: http.StatusConflict, message: "the order is " + o.Status}
		}
		if _, err := tx.Exec(r.Context(), "UPDATE products p SET stock = stock + i.quantity FROM order_items i WHERE i.order_id = $1 AND p.id = i.product_id", o.ID); err != nil {
			return err
		}
		o, err = scanOrder(tx.QueryRow(r.Context(), "UPDATE orders SET status = 'cancelled' WHERE id = $1 RETURNING "+orderCols, o.ID))
		return err
	})
	if err != nil {
		return err
	}
	r.send(http.StatusOK, o)
	return nil
}
