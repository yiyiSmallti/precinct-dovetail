package jsonrpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// A peer that never reads must not hold a call past its deadline.
func TestCallDeadlineWhilePeerNotReading(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := New(a, a, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Call(ctx, "x", map[string]int{"n": 1}, nil) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want deadline exceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Call stayed blocked in the write after its deadline")
	}
	// The stream was closed, so later writes fail instead of blocking.
	if err := c.Notify("y", nil); err == nil {
		t.Fatal("Notify on an aborted stream succeeded")
	}
}
