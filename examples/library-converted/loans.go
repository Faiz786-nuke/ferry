package main

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

var newLoan = []field{required("bookId", isInt)}

type loan struct {
	ID     int   `json:"id"`
	BookID int   `json:"bookId"`
	Taken  stamp `json:"takenAt"`
}

type loanState struct {
	loan
	Returned *stamp `json:"returnedAt"`
}

func (a *app) loans(r *request) error {
	type title struct {
		Title string `json:"title"`
		Price string `json:"price"`
	}
	type item struct {
		loanState
		Book title `json:"book"`
	}
	ctx := r.Context()
	rows, _ := a.db.Query(ctx, `SELECT l.id, l."bookId", l."takenAt", l."returnedAt", b.title, trim_scale(b.price)::text FROM "Loan" l JOIN "Book" b ON b.id = l."bookId"
		WHERE l."memberId" = $1 ORDER BY l."returnedAt" ASC NULLS FIRST, l.id DESC`, r.member.id)
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (i item, err error) {
		var returned *time.Time
		err = row.Scan(&i.ID, &i.BookID, (*time.Time)(&i.Taken), &returned, &i.Book.Title, &i.Book.Price)
		i.Returned = (*stamp)(returned)
		return i, err
	})
	if err != nil {
		return known(err)
	}
	if found == nil {
		found = []item{}
	}
	var sum *string
	if err := a.db.QueryRow(ctx, `SELECT trim_scale(sum(b.price))::text FROM "Book" b WHERE EXISTS (SELECT 1 FROM "Loan" l WHERE l."bookId" = b.id AND l."memberId" = $1 AND l."returnedAt" IS NULL)`, r.member.id).Scan(&sum); err != nil {
		return known(err)
	}
	var value any = 0 // a number, but the sum is a text
	if sum != nil {
		value = *sum
	}
	r.data(http.StatusOK, map[string]any{"member": r.member.email, "loans": found, "value": value})
	return nil
}

func (a *app) lend(r *request) error {
	in, err := validate(r.body, newLoan)
	if err != nil {
		return err
	}
	id, err := whole(in["bookId"].(float64))
	if err != nil {
		return errTooLarge // this query is written by hand, and only the database checks it
	}
	ctx := r.Context()
	var made loan
	err = pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		var copies, lent, mine int
		err := tx.QueryRow(ctx, `SELECT copies FROM "Book" WHERE id = $1 AND "deletedAt" IS NULL FOR UPDATE`, id).Scan(&copies)
		if errors.Is(err, pgx.ErrNoRows) {
			return exception(http.StatusBadRequest, "There is no such book")
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM "Loan" WHERE "bookId" = $1 AND "returnedAt" IS NULL), (SELECT count(*) FROM "Loan" WHERE "memberId" = $2 AND "returnedAt" IS NULL)`, id, r.member.id).
			Scan(&lent, &mine); err != nil {
			return err
		}
		if lent >= copies {
			return failure{http.StatusConflict, map[string]any{"message": "No copy left", "lent": lent}}
		}
		if r.member.level == "basic" && mine >= 2 {
			return failure{http.StatusConflict, map[string]any{"message": "Too many loans", "mine": mine}}
		}
		return tx.QueryRow(ctx, `INSERT INTO "Loan" ("bookId", "memberId", "takenAt") VALUES ($1, $2, $3) RETURNING id, "bookId", "takenAt"`, id, r.member.id, now()).
			Scan(&made.ID, &made.BookID, (*time.Time)(&made.Taken))
	})
	if err != nil {
		return known(err)
	}
	r.data(http.StatusCreated, made)
	return nil
}

func (a *app) giveBack(r *request) error {
	x, err := r.id()
	if err != nil {
		return err
	}
	id, err := whole(x)
	if err != nil {
		return err
	}
	var done loanState
	var returned stamp
	err = a.db.QueryRow(r.Context(), `UPDATE "Loan" SET "returnedAt" = $3 WHERE id = $1 AND "memberId" = $2 AND "returnedAt" IS NULL RETURNING id, "bookId", "takenAt", "returnedAt"`, id, r.member.id, now()).
		Scan(&done.ID, &done.BookID, (*time.Time)(&done.Taken), (*time.Time)(&returned))
	if errors.Is(err, pgx.ErrNoRows) {
		return refused(http.StatusNotFound, "Not Found")
	}
	if err != nil {
		return known(err)
	}
	done.Returned = &returned
	r.data(http.StatusOK, done)
	return nil
}
