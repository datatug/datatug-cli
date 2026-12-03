//go:build !cgo

package pipedatasets

import "context"

// Available reports whether this build can write and read pipeline datasets.
func Available() bool { return false }

func materialize(context.Context, string, string, int64) ([]Column, error) {
	return nil, ErrRequiresCGO
}

func readTable(context.Context, string, bool, ReadOptions, func([]byte) error) error {
	return ErrRequiresCGO
}

func queryTables(context.Context, map[string]string, string, func([]byte) error) error {
	return ErrRequiresCGO
}
