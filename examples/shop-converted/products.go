package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type product struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	Price       float64  `json:"price"`
	InStock     bool     `json:"inStock"`
	Tags        []string `json:"tags"`
	UpdatedAt   stamp    `json:"updatedAt"`
}

const productCols = "id, name, description, price::text, stock, tags, updated_at"

func scanProduct(row pgx.Row) (p product, err error) {
	var price string
	var stock int
	var updated time.Time
	if err = row.Scan(&p.ID, &p.Name, &p.Description, &price, &stock, &p.Tags, &updated); err != nil {
		return p, err
	}
	p.InStock, p.UpdatedAt = stock > 0, stamp(updated)
	p.Price, err = strconv.ParseFloat(price, 64)
	return p, err
}

// The old service looks names up in a JavaScript object, which also has these.
// They end up in the SQL and make it fail.
var inherited = map[string]bool{"constructor": true, "toString": true, "toLocaleString": true, "valueOf": true, "hasOwnProperty": true,
	"isPrototypeOf": true, "propertyIsEnumerable": true, "__proto__": true, "__defineGetter__": true, "__defineSetter__": true,
	"__lookupGetter__": true, "__lookupSetter__": true}

var sorts = map[string]string{"price": "products.price, id", "-price": "products.price DESC, id", "name": `products.name COLLATE "C", id`}

func (a *app) listProducts(r *request) error {
	q := query(r.URL.RawQuery)
	page := math.Max(1, leadingInt(value(q, "page", "1"), 1))
	limit := math.Min(50, math.Max(1, leadingInt(value(q, "limit", "10"), 10)))
	sort := value(q, "sort", "")
	if inherited[sort] {
		return errors.New("this order doesn't exist")
	}
	by, ok := sorts[sort]
	if !ok {
		by = "id"
	}
	tags := q["tag"]
	if tags == nil {
		tags = []string{}
	}
	offset := float64((page - 1) * limit)
	if offset >= math.MaxInt64 {
		return errors.New("the page is out of range")
	}
	const where = " FROM products WHERE NOT archived AND ($1 = '' OR name ILIKE '%' || $1 || '%') AND tags @> $2::text[]"
	text := value(q, "q", "")
	rows, err := a.db.Query(r.Context(), "SELECT "+productCols+where+" ORDER BY "+by+" LIMIT $3 OFFSET $4", text, tags, int64(limit), int64(offset))
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (product, error) { return scanProduct(row) })
	if err != nil {
		return err
	}
	var total float64
	if err := a.db.QueryRow(r.Context(), "SELECT count(*)::float8"+where, text, tags).Scan(&total); err != nil {
		return err
	}
	if page*limit < total {
		r.w.Header().Set("Link", fmt.Sprintf(`</products?page=%.0f&limit=%.0f>; rel="next"`, page+1, limit))
	}
	r.send(http.StatusOK, map[string]any{"items": items, "page": page, "pages": math.Ceil(total / limit), "total": total})
	return nil
}

func (a *app) getProduct(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	return r.product(http.StatusOK, a.db.QueryRow(r.Context(), "SELECT "+productCols+" FROM products WHERE id = $1 AND NOT archived", r.id))
}

func (r *request) product(status int, row pgx.Row) error {
	p, err := scanProduct(row)
	if err != nil {
		return missing(err)
	}
	if status == http.StatusCreated {
		r.w.Header().Set("Location", fmt.Sprintf("/products/%d", p.ID))
	}
	r.send(status, p)
	return nil
}

func productFields(required bool) []field {
	return []field{{name: "name", rule: isText(1, 120), required: required}, {name: "price", rule: isMoney, required: required},
		{name: "stock", rule: isWhole(0, 1e6), required: required}, {name: "description", rule: isText(0, 2000), nullable: true}, {name: "tags", rule: isTags}}
}

// column turns a checked JSON value into one for the database.
func column(name string, v any) any {
	switch x := v.(type) {
	case float64:
		if name == "stock" {
			return int64(x)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i], _ = e.(string)
		}
		return out
	}
	return v
}

func (a *app) createProduct(r *request) error {
	b, err := check(r.parsed, productFields(true)...)
	if err != nil {
		return err
	}
	tags, ok := b["tags"]
	if !ok {
		tags = []any{}
	}
	return r.product(http.StatusCreated, a.db.QueryRow(r.Context(), "INSERT INTO products (name, price, stock, description, tags) VALUES ($1, $2, $3, $4, $5) RETURNING "+productCols,
		b["name"], column("price", b["price"]), column("stock", b["stock"]), b["description"], column("tags", tags)))
}

func (a *app) updateProduct(r *request) error {
	b, err := check(r.parsed, productFields(false)...)
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return problem{status: http.StatusBadRequest, message: "nothing to change"}
	}
	if err := checkID(r.id); err != nil {
		return err
	}
	var set []string
	args := []any{r.id}
	for _, f := range productFields(false) { // the names come from this list, never from the client
		if v, ok := b[f.name]; ok {
			args = append(args, column(f.name, v))
			set = append(set, fmt.Sprintf("%s = $%d", f.name, len(args)))
		}
	}
	return r.product(http.StatusOK, a.db.QueryRow(r.Context(), "UPDATE products SET "+strings.Join(set, ", ")+", updated_at = now() WHERE id = $1 AND NOT archived RETURNING "+productCols, args...))
}

func (a *app) deleteProduct(r *request) error {
	if err := checkID(r.id); err != nil {
		return err
	}
	t, err := a.db.Exec(r.Context(), "UPDATE products SET archived = true WHERE id = $1 AND NOT archived", r.id)
	if err != nil {
		return err
	}
	if t.RowsAffected() == 0 {
		return errNotFound
	}
	r.w.WriteHeader(http.StatusNoContent)
	return nil
}
