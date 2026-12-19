// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import "sync"

// byteQueue is a FIFO of bytes kept in fixed-size chunks. A slice that is
// appended at the back and cut at the front copies everything still in it
// whenever it outgrows its array: for a send buffer of megabytes, several
// bytes copied for every byte written. Here a byte is copied in and copied
// out, once each.
type byteQueue struct {
	chunks []*queueBuf // each queueChunk long but the last, which fills up
	head   int         // bytes of chunks[0] already taken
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
		if k := len(q.chunks); k > 0 {
			last := q.chunks[k-1]
			if room := cap(last.b) - len(last.b); room > 0 {
				m := min(room, len(p))
				last.b = append(last.b, p[:m]...)
				p = p[m:]
				continue
			}
		}
		c := chunkPool.Get().(*queueBuf)
		c.b = c.b[:0]
		q.chunks = append(q.chunks, c)
	}
}

// appendAt appends n bytes starting off bytes from the front to dst.
func (q *byteQueue) appendAt(dst []byte, off, n int) []byte {
	off += q.head
	for _, c := range q.chunks {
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

// discard drops n bytes from the front.
func (q *byteQueue) discard(n int) {
	if n > q.n {
		n = q.n
	}
	q.n -= n
	for n > 0 {
		c := q.chunks[0]
		left := len(c.b) - q.head
		if n < left {
			q.head += n
			return
		}
		n -= left
		q.head = 0
		c.b = c.b[:0]
		chunkPool.Put(c)
		q.chunks[0] = nil
		q.chunks = q.chunks[1:]
	}
	if q.n == 0 && len(q.chunks) > 0 && q.head == len(q.chunks[0].b) {
		q.reset()
	}
}

// read moves up to len(p) bytes from the front into p.
func (q *byteQueue) read(p []byte) int {
	m := min(len(p), q.n)
	q.appendAt(p[:0], 0, m)
	q.discard(m)
	return m
}

// reset empties the queue, its chunks going back to the pool.
func (q *byteQueue) reset() {
	for _, c := range q.chunks {
		c.b = c.b[:0]
		chunkPool.Put(c)
	}
	q.chunks, q.head, q.n = nil, 0, 0
}
