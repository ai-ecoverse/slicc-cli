package link

func (s *Stream) LateFrameHold() func() {
	s.mu.Lock()
	return s.mu.Unlock
}

func (s *Stream) LateFrameBuffered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rlen
}

func (s *Stream) LateFrameOutstanding() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outstanding
}
