// Package provider exposes revisioned properties independently of the transport.
package provider

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
)

// ErrWrite means the device's write failed, unlike a failed read before or after it.
var ErrWrite = errors.New("failed to write property")

// State identifies a value within one provider lifetime.
type State[T comparable] struct {
	Value    T      `json:"value"`
	Revision uint64 `json:"revision"`
	Epoch    string `json:"epoch"`
	Conflict bool   `json:"conflict,omitempty"`
}

// Property serializes observations and edits across all callers.
type Property[T comparable] struct {
	mu    sync.Mutex
	valid func(T) bool
	read  func() (T, error)
	write func(T) error
	state State[T]
}

func newProperty[T comparable](valid func(T) bool, read func() (T, error), write func(T) error) *Property[T] {
	return &Property[T]{valid: valid, read: read, write: write, state: State[T]{Epoch: rand.Text()}}
}

func NewInteger(low, high int, read func() (int, error), write func(int) error) *Property[int] {
	return newProperty(func(value int) bool { return value >= low && value <= high }, read, write)
}

func NewBoolean(read func() (bool, error), write func(bool) error) *Property[bool] {
	return newProperty(func(bool) bool { return true }, read, write)
}

func (p *Property[T]) observe(written bool) (State[T], error) {
	value, err := p.read()
	if err != nil {
		return State[T]{}, err
	}
	if !p.valid(value) {
		return State[T]{}, errors.New("property outside its declared range")
	}
	if written || p.state.Revision == 0 || value != p.state.Value {
		p.state.Revision++
		p.state.Value = value
	}
	return p.state, nil
}

func (p *Property[T]) Read() (State[T], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observe(false)
}

// Write refreshes external changes before checking the caller's last observation.
// Always read back the device value because hardware can round the request.
func (p *Property[T]) Write(epoch string, base uint64, value T) (State[T], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.valid(value) {
		return State[T]{}, errors.New("invalid property value")
	}
	current, err := p.observe(false)
	if err != nil {
		return State[T]{}, err
	}
	if current.Epoch != epoch || current.Revision != base {
		current.Conflict = true
		return current, nil
	}
	return p.apply(value)
}

// Set serializes legacy writes with revisioned edits.
func (p *Property[T]) Set(value T) (State[T], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.valid(value) {
		return State[T]{}, errors.New("invalid property value")
	}
	return p.apply(value)
}

// Update sets a value computed from the current one.
func (p *Property[T]) Update(change func(T) T) (State[T], error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	current, err := p.observe(false)
	if err != nil {
		return State[T]{}, err
	}
	return p.apply(change(current.Value))
}

func (p *Property[T]) apply(value T) (State[T], error) {
	if err := p.write(value); err != nil {
		return State[T]{}, fmt.Errorf("%w: %w", ErrWrite, err)
	}
	return p.observe(true)
}
