// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import "math"

// lossAlarm is how unlikely a count of lost packets has to be, under the
// share a path has shown, for the path to be taken to lose otherwise: at
// another rate, or since a change.
const lossAlarm = 5e-4

// tooMany reports whether k or more of n things happening, each with chance
// q, is less likely than lossAlarm; tooFew, k or fewer. A count on the usual
// side of nq is neither, and is told so at once.
func tooMany(n, k int, q float64) bool {
	return float64(k) > float64(n)*q && binomUpperTail(n, k, q) < lossAlarm
}

func tooFew(n, k int, q float64) bool {
	return float64(k) < float64(n)*q && binomUpperTail(n, n-k, 1-q) < lossAlarm
}

// binomUpperTail is the chance of k or more of n, for k above nq, summed from k
// upwards and no further than it takes to pass lossAlarm: a count near nq is
// settled by its own chance.
func binomUpperTail(n, k int, q float64) float64 {
	if k <= 0 {
		return 1
	}
	if k > n || q <= 0 {
		return 0
	}
	if q >= 1 {
		return 1
	}
	t := math.Exp(logFact(n) - logFact(k) - logFact(n-k) + float64(k)*math.Log(q) + float64(n-k)*math.Log1p(-q))
	sum, odds := t, q/(1-q)
	for i := k; i < n && sum < lossAlarm && t > sum*1e-17; i++ {
		t *= float64(n-i) * invInt(i+1) * odds
		sum += t
	}
	return sum
}

func logChoose(a, b int) float64 { return logFact(a) - logFact(b) - logFact(a-b) }

// moreThan is the chance that, of n1 and n2 things of which k1 and k2
// happened, k1 or more fall in the first lot if every one of them had the
// same chance, whatever it is (Fisher's exact test): how likely it is that
// the first lot's share is no higher than the second's. Neither share is
// taken for the chance itself, so that one counted on a few dozen things
// weighs as little as it says.
func moreThan(n1, k1, n2, k2 int) float64 {
	if k1 <= 0 || n1 <= 0 || n2 <= 0 {
		return 1
	}
	if k1 > n1 {
		k1 = n1
	}
	if k2 < 0 {
		k2 = 0
	} else if k2 > n2 {
		k2 = n2
	}
	n, k := n1+n2, k1+k2
	all := logChoose(n, n1)
	sum := 0.0
	for x := k1; x <= min(k, n1); x++ {
		if k-x > n2 {
			continue // the second lot cannot hold the rest
		}
		t := math.Exp(logChoose(k, x) + logChoose(n-k, n1-x) - all)
		sum += t
		if t < sum*1e-12 {
			break
		}
	}
	return min(sum, 1)
}
