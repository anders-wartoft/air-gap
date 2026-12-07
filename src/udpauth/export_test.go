package udpauth

import "testing"

func (s *Sender) currentKeyID() [16]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return [16]byte{}
	}
	return s.current.id
}

// exchangeWithKeyID builds a valid exchange from this sender for a chosen key ID.
func (s *Sender) exchangeWithKeyID(t *testing.T, id [16]byte) [][]byte {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	k, err := s.newKeyLocked(id)
	if err != nil {
		t.Fatal(err)
	}
	return k.exchange
}

func (r *Receiver) hasKey(id [16]byte) bool {
	r.keysMu.RLock()
	defer r.keysMu.RUnlock()
	_, ok := r.keys[id]
	return ok
}
