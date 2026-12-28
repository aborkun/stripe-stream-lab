// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !unix

package main

func probeClientSORcvBufBytes() *int {
	return nil
}
