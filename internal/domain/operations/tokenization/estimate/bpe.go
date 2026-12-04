package estimate

import (
	"math/bits"
	"sync"
	"unicode/utf8"
)

const (
	smallPiece     = 32
	maxPiece       = 1 << 18
	maxPooledPiece = 1 << 14
)

type scratch struct {
	next, prev []int32
	rank       []uint32
	// heap packs rank<<32 | start so equal ranks tie-break leftmost.
	heap []uint64
}

var scratchPool sync.Pool

func pooledScratch() *scratch {
	if sc, ok := scratchPool.Get().(*scratch); ok {
		return sc
	}
	return new(scratch)
}

func getScratch(n int) *scratch {
	sc := pooledScratch()
	if cap(sc.next) < n {
		size := max(256, 1<<bits.Len(uint(n-1)))
		sc.next, sc.prev, sc.rank = make([]int32, size), make([]int32, size), make([]uint32, size)
		sc.heap = make([]uint64, 0, size)
	}
	sc.next, sc.prev, sc.rank = sc.next[:n], sc.prev[:n], sc.rank[:n]
	sc.heap = sc.heap[:0]
	return sc
}

func (sc *scratch) release() {
	if cap(sc.next) <= maxPooledPiece {
		scratchPool.Put(sc)
	}
}

func (v *vocab) countPiece(p string) int {
	if v.rank(p) != noRank {
		return 1
	}
	if len(p) <= smallPiece {
		var bounds [smallPiece + 1]uint8
		return v.mergeSmall(p, &bounds)
	}
	count := 0
	for len(p) > maxPiece {
		n := chunkLen(p)
		count += v.countLarge(p[:n])
		p = p[n:]
	}
	return count + v.countLarge(p)
}

func chunkLen(p string) int {
	for n := maxPiece; n > maxPiece-utf8.UTFMax; n-- {
		if utf8.RuneStart(p[n]) {
			return n
		}
	}
	return maxPiece
}

func (v *vocab) countLarge(p string) int {
	sc := getScratch(len(p))
	defer sc.release()
	return v.mergeLarge(p, sc)
}

func (v *vocab) mergeSmall(p string, bounds *[smallPiece + 1]uint8) int {
	var ranks [smallPiece]uint32
	parts := len(p)
	for i := 0; i <= parts; i++ {
		bounds[i] = uint8(i)
	}
	for i := 0; i+1 < parts; i++ {
		ranks[i] = v.rank(p[i : i+2])
	}
	for parts > 1 {
		best, at := uint32(noRank), -1
		for i, r := range ranks[:parts-1] {
			if r < best {
				best, at = r, i
			}
		}
		if at < 0 {
			break
		}
		copy(bounds[at+1:parts], bounds[at+2:parts+1])
		if at+2 < parts {
			copy(ranks[at+1:], ranks[at+2:parts-1])
		}
		parts--
		if at > 0 {
			ranks[at-1] = v.rank(p[bounds[at-1]:bounds[at+1]])
		}
		if at < parts-1 {
			ranks[at] = v.rank(p[bounds[at]:bounds[at+2]])
		}
	}
	return parts
}

// mergeLarge uses a lazy min-heap over a doubly linked list of byte offsets;
// popped entries whose rank no longer matches rank[i] are stale and skipped.
func (v *vocab) mergeLarge(p string, sc *scratch) int {
	n := len(p)
	next, prev, rank := sc.next, sc.prev, sc.rank
	for i := range n {
		next[i], prev[i] = int32(i+1), int32(i-1)
	}
	rank[n-1] = noRank
	for i := range n - 1 {
		r := v.rank(p[i : i+2])
		rank[i] = r
		if r != noRank {
			sc.heap = append(sc.heap, uint64(r)<<32|uint64(i))
		}
	}
	heapify(sc.heap)
	parts := n
	for len(sc.heap) > 0 {
		e := sc.heap[0]
		sc.heap = popHeap(sc.heap)
		i, r := int32(e), uint32(e>>32)
		if rank[i] != r {
			continue
		}
		j := next[i]
		k := next[j]
		next[i], rank[j] = k, noRank
		if int(k) < n {
			prev[k] = i
		}
		parts--
		rank[i] = noRank
		if int(k) < n {
			if merged := v.rank(p[i:next[k]]); merged != noRank {
				rank[i] = merged
				sc.heap = pushHeap(sc.heap, uint64(merged)<<32|uint64(i))
			}
		}
		if q := prev[i]; q >= 0 {
			rank[q] = noRank
			if merged := v.rank(p[q:k]); merged != noRank {
				rank[q] = merged
				sc.heap = pushHeap(sc.heap, uint64(merged)<<32|uint64(q))
			}
		}
	}
	return parts
}

func heapify(h []uint64) {
	for i := len(h)/2 - 1; i >= 0; i-- {
		siftDown(h, i)
	}
}

func pushHeap(h []uint64, e uint64) []uint64 {
	h = append(h, e)
	for i := len(h) - 1; i > 0; {
		parent := (i - 1) / 2
		if h[parent] <= h[i] {
			break
		}
		h[parent], h[i] = h[i], h[parent]
		i = parent
	}
	return h
}

func popHeap(h []uint64) []uint64 {
	last := len(h) - 1
	h[0] = h[last]
	h = h[:last]
	siftDown(h, 0)
	return h
}

func siftDown(h []uint64, i int) {
	for {
		child := 2*i + 1
		if child >= len(h) {
			return
		}
		if child+1 < len(h) && h[child+1] < h[child] {
			child++
		}
		if h[i] <= h[child] {
			return
		}
		h[i], h[child] = h[child], h[i]
		i = child
	}
}
