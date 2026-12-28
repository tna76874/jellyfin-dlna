package stream

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPoolLimits(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct{ size, mem, per, budget int64 }{
		{32 * mb, 1024 * mb, 32 * mb, 128 * mb},
		{32 * mb, 0, 32 * mb, 128 * mb},
		{1024 * mb, 512 * mb, 128 * mb, 128 * mb},
		{0, 1024 * mb, 2 * chunkSize, 2 * chunkSize},
	} {
		if p := NewPool(c.size, c.mem); p.PerStream() != c.per || p.Budget() != c.budget {
			t.Errorf("%+v: %d %d", c, p.PerStream(), p.Budget())
		}
	}
	if MemTotal() < 64*mb {
		t.Error("Arbeitsspeicher nicht erkannt")
	}
}

func TestBufferLimitAndDrain(t *testing.T) {
	p := NewPool(1<<20, 0)
	b := newBuffer(p)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	for {
		s, err := b.reserve(ctx)
		if err != nil {
			break // voll
		}
		b.commit(len(s))
	}
	if b.buffered() != p.PerStream() {
		t.Errorf("%d Bytes gepuffert, Grenze %d", b.buffered(), p.PerStream())
	}
	broken := errors.New("kaputt")
	b.close(broken)
	var n int64
	for {
		s, err := b.next(context.Background())
		if len(s) == 0 {
			if err != broken {
				t.Errorf("Fehler %v", err)
			}
			break
		}
		n += int64(len(s))
		b.consume(len(s))
	}
	if n != p.PerStream() {
		t.Errorf("%d Bytes gelesen", n)
	}
	b.release()
	if p.used != 0 || p.free != nil {
		t.Errorf("Speicher nicht zurückgegeben: %d", p.used)
	}
}
