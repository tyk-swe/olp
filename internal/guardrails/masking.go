package guardrails

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
)

// Masking belongs to a single caller request, including retries. It must never
// be persisted or placed on a process-wide cache.
type Masking struct {
	mu        sync.Mutex
	prefix    string
	values    map[string]string
	originals map[string]string
	replacer  *strings.Replacer
}

func (m *Masking) placeholder(value string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		m.prefix = "[OLP_" + hex.EncodeToString(nonce[:]) + "_"
		m.values = map[string]string{}
		m.originals = map[string]string{}
	}
	if p, ok := m.originals[value]; ok {
		return p, nil
	}
	if len(m.values) >= MaxFindings {
		return "", ErrEvaluation
	}
	p := fmt.Sprintf("%s%d]", m.prefix, len(m.values))
	m.values[p] = value
	m.originals[value] = p
	m.replacer = nil
	return p, nil
}

func (m *Masking) Restore(text string) string {
	if m == nil {
		return text
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prefix == "" || !strings.Contains(text, m.prefix) {
		return text
	}
	if m.replacer == nil {
		// Replace in a single pass: a restored value must never itself be treated
		// as a placeholder chosen by a caller.
		pairs := make([]string, 0, len(m.values)*2)
		for p, v := range m.values {
			pairs = append(pairs, p, v)
		}
		m.replacer = strings.NewReplacer(pairs...)
	}
	return m.replacer.Replace(text)
}
