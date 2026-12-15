package document

import (
	"testing"
)

func TestStoreReserve(t *testing.T) {
	s := newStore(nil)
	if s.addChunk != -1 || s.used != 0 || len(s.chunks) != 0 {
		t.Fatalf("new store state: addChunk=%d used=%d chunks=%d", s.addChunk, s.used, len(s.chunks))
	}
	c0, off := s.reserve(10)
	if c0 != 0 || off != 0 || s.used != 10 || s.addChunk != 0 {
		t.Fatalf("reserve(10): chunk=%d off=%d used=%d addChunk=%d", c0, off, s.used, s.addChunk)
	}
	ptr0 := s.chunks[0]
	c1, off1 := s.reserve(chunkSize - 10)
	if c1 != 0 || off1 != 10 || s.used != chunkSize {
		t.Fatalf("fill chunk: chunk=%d off=%d used=%d", c1, off1, s.used)
	}
	c2, off2 := s.reserve(5)
	if c2 != 1 || off2 != 0 || s.used != 5 || len(s.chunks) != 2 {
		t.Fatalf("new chunk: chunk=%d off=%d used=%d chunks=%d", c2, off2, s.used, len(s.chunks))
	}
	if s.chunks[0] != ptr0 {
		t.Fatal("earlier chunk pointer changed")
	}
	s.writeAt(c2, off2, []byte("hello"))
	if string(s.chunks[1][:5]) != "hello" {
		t.Fatalf("writeAt wrote %q", s.chunks[1][:5])
	}
}

func TestStoreReservePanics(t *testing.T) {
	tests := []int32{0, -1, chunkSize + 1}
	for _, k := range tests {
		s := newStore(nil)
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("reserve(%d) did not panic", k)
				}
			}()
			s.reserve(k)
		}()
	}
}

func TestStoreTryExtend(t *testing.T) {
	s := newStore(nil)
	if _, _, ok := s.tryExtend(0, 0, 1); ok {
		t.Fatal("tryExtend succeeded before any add chunk exists")
	}
	chunkIdx, off := s.reserve(5)
	if chunkIdx != 0 || off != 0 {
		t.Fatalf("reserve: %d %d", chunkIdx, off)
	}
	if _, _, ok := s.tryExtend(0, 5, 0); ok {
		t.Fatal("tryExtend(0) succeeded")
	}
	if _, _, ok := s.tryExtend(1, 5, 1); ok {
		t.Fatal("tryExtend accepted wrong chunk")
	}
	if _, _, ok := s.tryExtend(0, 4, 1); ok {
		t.Fatal("tryExtend accepted wrong end")
	}
	if _, _, ok := s.tryExtend(0, 5, chunkSize+1); ok {
		t.Fatal("tryExtend accepted oversized copy")
	}
	c, o, ok := s.tryExtend(0, 5, 3)
	if !ok || c != 0 || o != 5 || s.used != 8 {
		t.Fatalf("tryExtend success: ok=%v chunk=%d off=%d used=%d", ok, c, o, s.used)
	}
	if _, _, ok := s.tryExtend(0, 8, chunkSize); ok {
		t.Fatal("tryExtend accepted copy past chunk end")
	}
	s.writeAt(c, o, []byte("abc"))
	if string(s.chunks[0][5:8]) != "abc" {
		t.Fatalf("extended bytes %q", s.chunks[0][5:8])
	}
}

func TestStoreAddCapacity(t *testing.T) {
	s := newStore(nil)
	s.mu.Lock()
	if got := s.addCapacityLocked(); got != 0 {
		t.Fatalf("empty capacity %d", got)
	}
	s.mu.Unlock()
	s.reserve(100)
	s.mu.Lock()
	if got := s.addCapacityLocked(); got != 100 {
		t.Fatalf("capacity %d, want 100", got)
	}
	s.mu.Unlock()
	s.reserve(chunkSize)
	s.mu.Lock()
	if got := s.addCapacityLocked(); got != 2*chunkSize {
		t.Fatalf("capacity %d, want %d", got, 2*chunkSize)
	}
	s.mu.Unlock()

	// Original chunks are not counted as add capacity.
	o := newStore(nil)
	o.chunks = []*chunk{new(chunk)}
	o.lineIdx = []*lineIndex{nil}
	o.origChunks = 1
	o.mu.Lock()
	if got := o.addCapacityLocked(); got != 0 {
		t.Fatalf("original-only capacity %d", got)
	}
	o.mu.Unlock()
	o.reserve(7)
	o.mu.Lock()
	if got := o.addCapacityLocked(); got != 7 {
		t.Fatalf("mixed capacity %d", got)
	}
	o.mu.Unlock()
}
