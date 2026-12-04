package estimate

import (
	_ "embed"
	"fmt"
	"sync"
)

//go:embed ranks/o200k_base.bin
var o200kRanks string

//go:embed ranks/cl100k_base.bin
var cl100kRanks string

type Encoding struct {
	name  string
	ranks string
	scan  scanner

	once    sync.Once
	vocab   *vocab
	classes *classTable
	err     error
}

var (
	O200kBase  = &Encoding{name: "o200k_base", ranks: o200kRanks, scan: scanO200k}
	CL100kBase = &Encoding{name: "cl100k_base", ranks: cl100kRanks, scan: scanCL100k}
)

func (e *Encoding) Name() string { return e.name }

func (e *Encoding) load() error {
	e.once.Do(func() {
		e.classes = classes()
		if e.vocab, e.err = newVocab(e.ranks); e.err != nil {
			e.err = fmt.Errorf("%s: %w", e.name, e.err)
		}
	})
	return e.err
}

func (e *Encoding) Count(text string) (int, error) {
	n, _, err := e.countPrefix(text, len(text))
	return n, err
}

func (e *Encoding) countPrefix(text string, limit int) (tokens, covered int, err error) {
	if err := e.load(); err != nil {
		return 0, 0, err
	}
	for covered < len(text) {
		end := e.scan(e.classes, text, covered)
		if end > limit {
			break
		}
		tokens += e.vocab.countPiece(text[covered:end])
		covered = end
	}
	return tokens, covered, nil
}

func Preload() error {
	for _, e := range []*Encoding{O200kBase, CL100kBase} {
		if err := e.load(); err != nil {
			return err
		}
	}
	return nil
}
