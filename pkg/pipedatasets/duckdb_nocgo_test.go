//go:build !cgo

package pipedatasets

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A build without cgo keeps the listings and answers ErrRequiresCGO wherever
// rows would be written or read, before it touches the store.
func TestRequiresCGO(t *testing.T) {
	assert.False(t, Available())
	s := newTestStore(t)
	ctx := context.Background()
	none := func([]byte) error { return nil }

	_, err := s.NewWriter("a")
	assert.ErrorIs(t, err, ErrRequiresCGO)
	_, err = s.NewWriter("Bad")
	assert.ErrorContains(t, err, "invalid pipeline dataset name")

	fakeDataset(t, s, Provenance{Name: "a", Rows: 1})
	assert.ErrorIs(t, s.Read(ctx, "a", ReadOptions{}, none), ErrRequiresCGO)
	assert.ErrorIs(t, s.Query(ctx, "select 1", []string{"a"}, none), ErrRequiresCGO)

	_, err = materialize(ctx, "", "", 0)
	assert.ErrorIs(t, err, ErrRequiresCGO)
	assert.ErrorIs(t, readTable(ctx, "", false, ReadOptions{}, none), ErrRequiresCGO)
	assert.ErrorIs(t, queryTables(ctx, nil, "", none), ErrRequiresCGO)
}
