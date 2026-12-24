package orchestrator

import (
	"context"
	"errors"
	"github.com/ArturSaleev/MCPBox/internal/models"
	"io"
	"testing"
	"time"
)

func TestBlockedStdinHonorsDeadline(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	r := NewServerRunner(models.MCPServer{})
	r.running = true
	r.stdin = writer
	r.writeGate = make(chan struct{}, 1)
	for _, id := range []string{"1", "2"} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, err := r.SendAndWait(ctx, []byte(`{"jsonrpc":"2.0","method":"tools/list","id":`+id+`}`))
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || len(r.pending) != 0 {
			t.Fatalf("pending %d: %v", len(r.pending), err)
		}
	}
	if len(r.writeGate) != 1 {
		t.Fatal("blocked writer lost ownership")
	}
}
