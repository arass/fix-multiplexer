package fixadapter

import (
	"bytes"
	"crypto/sha256"
	"sync"
)

// The private TLS bridge can split or combine frames. Match successful
// external writes to QuickFIX's ordered, complete OnOutgoing frames by length
// and digest, without assuming either callback wins the race. Only diagnostics
// stop on a mismatch or limit. Never delay forwarding to wait for a match.
type writeStream struct {
	mu      sync.Mutex
	trace   *frameTrace
	frames  []writeFrame
	data    bytes.Buffer
	stopped bool
}

type writeFrame struct {
	info frameInfo
	size int
	hash [sha256.Size]byte
}

func (s *writeStream) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset(false)
}

func (s *writeStream) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset(true)
}

func (s *writeStream) reset(stopped bool) {
	s.frames = nil
	clear(s.data.Bytes())
	s.data = bytes.Buffer{}
	s.stopped = stopped
}

func (s *writeStream) handoff(id string, b []byte, info frameInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if len(s.frames) >= 4096 {
		s.lost(id, "frame_limit")
		return
	}
	s.frames = append(s.frames, writeFrame{info, len(b), sha256.Sum256(b)})
	s.match(id)
}

func (s *writeStream) written(id string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if len(b) > (2<<20)-s.data.Len() {
		s.lost(id, "byte_limit")
		return
	}
	s.data.Write(b)
	s.match(id)
}

func (s *writeStream) match(id string) {
	for len(s.frames) > 0 && s.data.Len() >= s.frames[0].size {
		f := s.frames[0]
		s.frames = s.frames[1:]
		data := s.data.Next(f.size)
		match := sha256.Sum256(data) == f.hash
		clear(data)
		if !match {
			s.lost(id, "frame_mismatch")
			return
		}
		s.trace.confirm(id, f.info, f.size)
	}
}

func (s *writeStream) lost(id, reason string) {
	s.reset(true)
	s.trace.rec.TraceLost(id, reason)
}
