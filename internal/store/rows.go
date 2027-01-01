package store

import (
	"database/sql"

	"murilinho/internal/base"
)

// Rows reads every row as an object, by column name.
func Rows(tx *sql.Tx, q string, args ...any) ([]base.Object, error) {
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []base.Object{}
	for rows.Next() {
		values := make([]any, len(names))
		ptr := make([]any, len(names))
		for i := range ptr {
			ptr[i] = &values[i]
		}
		if err = rows.Scan(ptr...); err != nil {
			return nil, err
		}
		v := base.Object{}
		for i, n := range names {
			v[n] = values[i]
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// One reads the first row, or an empty object.
func One(tx *sql.Tx, q string, args ...any) (base.Object, error) {
	a, err := Rows(tx, q, args...)
	if err != nil || len(a) == 0 {
		return base.Object{}, err
	}
	return a[0], nil
}

func Exec(tx *sql.Tx, q string, args ...any) error { _, err := tx.Exec(q, args...); return err }

// Int reads a whole number of a row.
func Int(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		if n == float64(int64(n)) {
			return int64(n)
		}
	case int:
		return int64(n)
	}
	return 0
}

// Flag reads a yes or no of a row.
func Flag(v any) bool { return v == true || Int(v) == 1 }

// Float reads a number of a row.
func Float(v any) float64 {
	if x, ok := v.(float64); ok {
		return x
	}
	return float64(Int(v))
}
