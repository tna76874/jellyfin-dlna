package stream

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
)

const (
	chunkSize = 256 << 10
	minChunks = 2 // auch ohne Vorauslesen nötig
	// So viele volle Puffer dürfen gleichzeitig bestehen, wenn der RAM reicht.
	fullBuffers = 4
)

// Pool verteilt den Speicher für Vorauslese-Puffer. Er begrenzt die Summe
// aller Streams, damit auch viele Verbindungen den Pi nicht überlasten.
type Pool struct {
	perStream int // Blöcke je Stream
	budget    int // Blöcke insgesamt

	mu   sync.Mutex
	used int
	free [][]byte
}

// NewPool plant size Bytes je Stream ein, insgesamt aber höchstens ein Viertel
// des Arbeitsspeichers. memTotal 0 bedeutet unbekannt.
func NewPool(size, memTotal int64) *Pool {
	budget := size * fullBuffers
	if memTotal > 0 {
		budget = min(budget, memTotal/4)
	}
	return &Pool{
		perStream: max(int(min(size, budget)/chunkSize), minChunks),
		budget:    max(int(budget/chunkSize), minChunks),
	}
}

// PerStream ist die tatsächliche Puffergröße je Stream in Bytes.
func (p *Pool) PerStream() int64 { return int64(p.perStream) * chunkSize }

// Budget ist die Obergrenze aller Puffer in Bytes.
func (p *Pool) Budget() int64 { return int64(p.budget) * chunkSize }

// get liefert einen Block oder nil, wenn das Budget erschöpft ist. force gilt
// für den ersten Block eines Streams: So kann kein Stream verhungern, nur
// weil pausierte Geräte den Speicher halten.
func (p *Pool) get(force bool) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.used >= p.budget && !force {
		return nil
	}
	p.used++
	if n := len(p.free); n > 0 {
		c := p.free[n-1]
		p.free = p.free[:n-1]
		return c
	}
	return make([]byte, chunkSize)
}

func (p *Pool) put(chunks ...[]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used -= len(chunks)
	p.free = append(p.free, chunks...)
	if p.used == 0 {
		p.free = nil // ohne Streams keinen Speicher festhalten
	}
}

// buffer ist eine Warteschlange zwischen genau einem Schreiber (Jellyfin) und
// genau einem Leser (TV).
type buffer struct {
	pool  *Pool
	data  chan struct{} // es gibt Neues zu lesen
	space chan struct{} // es wurde Platz frei

	mu     sync.Mutex
	chunks [][]byte
	r, w   int // Position im ersten und im letzten Block
	closed bool
	err    error
}

func newBuffer(p *Pool) *buffer {
	return &buffer{pool: p, data: make(chan struct{}, 1), space: make(chan struct{}, 1)}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// reserve liefert freien Platz zum Beschreiben und wartet nötigenfalls.
func (b *buffer) reserve(ctx context.Context) ([]byte, error) {
	for {
		if s := b.tryReserve(); s != nil {
			return s, nil
		}
		select {
		case <-b.space:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (b *buffer) tryReserve() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(b.chunks)
	if n == 0 || b.w == chunkSize {
		if n >= b.pool.perStream {
			return nil
		}
		c := b.pool.get(n == 0)
		if c == nil {
			return nil
		}
		b.chunks = append(b.chunks, c)
		b.w = 0
		n++
	}
	return b.chunks[n-1][b.w:]
}

// commit gibt n geschriebene Bytes zum Lesen frei.
func (b *buffer) commit(n int) {
	b.mu.Lock()
	b.w += n
	b.mu.Unlock()
	signal(b.data)
}

// close beendet das Schreiben. Der Leser erhält vorher noch alles Gepufferte.
func (b *buffer) close(err error) {
	b.mu.Lock()
	b.closed, b.err = true, err
	b.mu.Unlock()
	signal(b.data)
}

// next liefert die nächsten Bytes. Ein leeres Ergebnis ohne Kontextfehler
// bedeutet das Ende, err ist dann der Fehler des Schreibers.
func (b *buffer) next(ctx context.Context) ([]byte, error) {
	for {
		b.mu.Lock()
		if len(b.chunks) > 0 {
			end := chunkSize
			if len(b.chunks) == 1 {
				end = b.w
			}
			if b.r < end {
				s := b.chunks[0][b.r:end]
				b.mu.Unlock()
				return s, nil
			}
		}
		closed, err := b.closed, b.err
		b.mu.Unlock()
		if closed {
			return nil, err
		}
		select {
		case <-b.data:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// consume gibt n gelesene Bytes frei.
func (b *buffer) consume(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.r += n
	if b.r == chunkSize {
		b.pool.put(b.chunks[0])
		b.chunks[0] = nil
		b.chunks = b.chunks[1:]
		b.r = 0
		signal(b.space)
	}
}

// buffered ist die Zahl der Bytes im Puffer.
func (b *buffer) buffered() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.chunks) == 0 {
		return 0
	}
	return int64(len(b.chunks)-1)*chunkSize + int64(b.w-b.r)
}

// release gibt den Speicher zurück. Leser und Schreiber müssen fertig sein.
func (b *buffer) release() {
	b.pool.put(b.chunks...)
	b.chunks = nil
}

// MemTotal liefert den Arbeitsspeicher des Rechners in Bytes, 0 falls
// unbekannt.
func MemTotal() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		if v, ok := strings.CutPrefix(s.Text(), "MemTotal:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), " kB"), 10, 64)
			return kb << 10
		}
	}
	return 0
}
