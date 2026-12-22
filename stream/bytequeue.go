// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import "sync"

// byteQueue is a FIFO of bytes kept in fixed-size chunks. A slice that is
// appended at the back and cut at the front copies everything still in it
// whenever it outgrows its array: for a send buffer of megabytes, several
// bytes copied for every byte written. Here a byte is copied in and copied
// out, once each.
type byteQueue struct {
	chunks []*queueBuf // active chunks live in chunks[first:]
	first  int         // index of front chunk in chunks
	head   int         // bytes of chunks[first] already taken
	n      int
}

const queueChunk = 32 << 10

type queueBuf struct {
	b []byte
}

var chunkPool = sync.Pool{New: func() any { return &queueBuf{b: make([]byte, 0, queueChunk)} }}

func (q *byteQueue) len() int { return q.n }

func (q *byteQueue) push(p []byte) {
	q.n += len(p)
	for len(p) > 0 {
		if k := len(q.chunks); k > q.first {
			last := q.chunks[k-1]
			if room := cap(last.b) - len(last.b); room > 0 {
				m := min(room, len(p))
				last.b = append(last.b, p[:m]...)
				p = p[m:]
				continue
			}
		}
		if q.first > 0 && len(q.chunks) == cap(q.chunks) {
			alive := copy(q.chunks, q.chunks[q.first:])
			clear(q.chunks[alive:])
			q.chunks = q.chunks[:alive]
			q.first = 0
		}
		c := chunkPool.Get().(*queueBuf)
		c.b = c.b[:0]
		q.chunks = append(q.chunks, c)
	}
}

// appendAt appends n bytes starting off bytes from the front to dst.
func (q *byteQueue) appendAt(dst []byte, off, n int) []byte {
	off += q.head
	for _, c := range q.chunks[q.first:] {
		if n == 0 {
			break
		}
		if off >= len(c.b) {
			off -= len(c.b)
			continue
		}
		m := min(len(c.b)-off, n)
		dst = append(dst, c.b[off:off+m]...)
		n -= m
		off = 0
	}
	return dst
}

// takeAppend appends up to n bytes from the front to dst and discards them in
// one pass (hot path for Stream.takeBytes).
func (q *byteQueue) takeAppend(dst []byte, n int) []byte {
	if n > q.n {
		n = q.n
	}
	if n <= 0 {
		return dst
	}
	// Fast path: entire read satisfied inside the front chunk without releasing it.
	c := q.chunks[q.first]
	left := len(c.b) - q.head
	if n < left {
		dst = append(dst, c.b[q.head:q.head+n]...)
		q.head += n
		q.n -= n
		return dst
	}
	q.n -= n
	for n > 0 {
		c = q.chunks[q.first]
		left = len(c.b) - q.head
		if n < left {
			dst = append(dst, c.b[q.head:q.head+n]...)
			q.head += n
			return dst
		}
		dst = append(dst, c.b[q.head:]...)
		n -= left
		q.head = 0
		c.b = c.b[:0]
		chunkPool.Put(c)
		q.chunks[q.first] = nil
		q.first++
	}
	if q.first == len(q.chunks) {
		q.chunks = q.chunks[:0]
		q.first = 0
	}
	return dst
}

// discard drops n bytes from the front.
func (q *byteQueue) discard(n int) {
	if n > q.n {
		n = q.n
	}
	q.n -= n
	for n > 0 {
		c := q.chunks[q.first]
		left := len(c.b) - q.head
		if n < left {
			q.head += n
			return
		}
		n -= left
		q.head = 0
		c.b = c.b[:0]
		chunkPool.Put(c)
		q.chunks[q.first] = nil
		q.first++
	}
	if q.first == len(q.chunks) {
		q.chunks = q.chunks[:0]
		q.first = 0
	} else if q.n == 0 && q.head == len(q.chunks[q.first].b) {
		q.reset()
	}
}

// read moves up to len(p) bytes from the front into p in one pass.
func (q *byteQueue) read(p []byte) int {
	m := min(len(p), q.n)
	if m <= 0 {
		return 0
	}
	c := q.chunks[q.first]
	left := len(c.b) - q.head
	if m < left {
		copy(p[:m], c.b[q.head:q.head+m])
		q.head += m
		q.n -= m
		return m
	}
	q.n -= m
	rem := m
	dst := p[:m]
	for rem > 0 {
		c = q.chunks[q.first]
		left = len(c.b) - q.head
		if rem < left {
			copy(dst, c.b[q.head:q.head+rem])
			q.head += rem
			return m
		}
		copy(dst, c.b[q.head:])
		dst = dst[left:]
		rem -= left
		q.head = 0
		c.b = c.b[:0]
		chunkPool.Put(c)
		q.chunks[q.first] = nil
		q.first++
	}
	if q.first == len(q.chunks) {
		q.chunks = q.chunks[:0]
		q.first = 0
	}
	return m
}

// reset empties the queue, its chunks going back to the pool.
func (q *byteQueue) reset() {
	for i := q.first; i < len(q.chunks); i++ {
		c := q.chunks[i]
		c.b = c.b[:0]
		chunkPool.Put(c)
		q.chunks[i] = nil
	}
	q.chunks = q.chunks[:0]
	q.first, q.head, q.n = 0, 0, 0
}
