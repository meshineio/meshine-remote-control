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
type State struct {
	Value    int    `json:"value"`
	Revision uint64 `json:"revision"`
	Epoch    string `json:"epoch"`
	Conflict bool   `json:"conflict,omitempty"`
}

// Integer serializes observations and edits across all callers.
type Integer struct {
	mu        sync.Mutex
	low, high int
	read      func() (int, error)
	write     func(int) error
	state     State
}

func NewInteger(low, high int, read func() (int, error), write func(int) error) *Integer {
	return &Integer{low: low, high: high, read: read, write: write, state: State{Epoch: rand.Text()}}
}

func (p *Integer) observe(written bool) (State, error) {
	value, err := p.read()
	if err != nil {
		return State{}, err
	}
	if value < p.low || value > p.high {
		return State{}, errors.New("property outside its declared range")
	}
	if written || p.state.Revision == 0 || value != p.state.Value {
		p.state.Revision++
		p.state.Value = value
	}
	return p.state, nil
}

func (p *Integer) Read() (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observe(false)
}

// Write refreshes external changes before checking the caller's last observation.
// Always read back the device value because hardware can round the request.
func (p *Integer) Write(epoch string, base uint64, value int) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if value < p.low || value > p.high {
		return State{}, errors.New("invalid property value")
	}
	current, err := p.observe(false)
	if err != nil {
		return State{}, err
	}
	if current.Epoch != epoch || current.Revision != base {
		current.Conflict = true
		return current, nil
	}
	return p.apply(value)
}

// Set serializes legacy writes with revisioned edits.
func (p *Integer) Set(value int) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if value < p.low || value > p.high {
		return State{}, errors.New("invalid property value")
	}
	return p.apply(value)
}

func (p *Integer) apply(value int) (State, error) {
	if err := p.write(value); err != nil {
		return State{}, fmt.Errorf("%w: %w", ErrWrite, err)
	}
	return p.observe(true)
}
