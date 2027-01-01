package provider_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xconnio/remotecontrol-app/internal/provider"
)

func TestInteger(t *testing.T) {
	value := 20
	writes := 0
	p := provider.NewInteger(0, 100, func() (int, error) { return value, nil }, func(v int) error {
		writes++
		if v == 99 {
			return errors.New("unavailable")
		}
		value = v / 10 * 10
		return nil
	})
	first, err := p.Read()
	require.NoError(t, err)
	require.NotEmpty(t, first.Epoch)
	require.EqualValues(t, 1, first.Revision)
	same, err := p.Read()
	require.NoError(t, err)
	require.Equal(t, first, same)
	_, err = p.Write(first.Epoch, 1, 101)
	require.Error(t, err)
	stale, err := p.Write("previous", 1, 80)
	require.NoError(t, err)
	require.True(t, stale.Conflict)
	value = 30
	changed, err := p.Write(first.Epoch, 1, 80)
	require.NoError(t, err)
	require.True(t, changed.Conflict)
	require.Equal(t, 30, changed.Value)
	require.Zero(t, writes)
	_, err = p.Write(first.Epoch, 2, 99)
	require.Error(t, err)
	rounded, err := p.Write(first.Epoch, 2, 34)
	require.NoError(t, err)
	require.False(t, rounded.Conflict)
	require.Equal(t, 30, rounded.Value)
	require.EqualValues(t, 3, rounded.Revision)
	legacy, err := p.Set(60)
	require.NoError(t, err)
	require.EqualValues(t, 4, legacy.Revision)
	conflict, err := p.Write(first.Epoch, 3, 20)
	require.NoError(t, err)
	require.True(t, conflict.Conflict)
	require.Equal(t, 60, value)
}

func TestConcurrentEdits(t *testing.T) {
	value := 10
	writes := 0
	p := provider.NewInteger(0, 100, func() (int, error) { return value, nil }, func(v int) error {
		writes++
		value = v
		return nil
	})
	initial, err := p.Read()
	require.NoError(t, err)
	var group sync.WaitGroup
	for i := range 10 {
		group.Go(func() {
			if _, err := p.Write(initial.Epoch, initial.Revision, i); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	require.Equal(t, 1, writes)
}
