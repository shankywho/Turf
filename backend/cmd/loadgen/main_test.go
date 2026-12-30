package main

import (
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	if got := percentile(nil, 0.95); got != 0 {
		t.Fatalf("expected 0 for empty slice, got %v", got)
	}
	vals := []time.Duration{
		1 * time.Millisecond,
		2 * time.Millisecond,
		3 * time.Millisecond,
		4 * time.Millisecond,
		5 * time.Millisecond,
	}
	if got := percentile(vals, 0.50); got != 3*time.Millisecond {
		t.Fatalf("expected p50=3ms, got %v", got)
	}
	if got := percentile(vals, 1.00); got != 5*time.Millisecond {
		t.Fatalf("expected max=5ms, got %v", got)
	}
}

func TestHashBlocksDeterministic(t *testing.T) {
	a := make([]botBlock, 3)
	b := make([]botBlock, 3)
	a[1] = botBlock{ownerID: "u1", version: 2}
	b[1] = botBlock{ownerID: "u1", version: 2}

	ha := hashBlocks(a)
	hb := hashBlocks(b)
	if ha != hb {
		t.Fatalf("expected deterministic identical hashes, got %s vs %s", ha, hb)
	}

	b[1].version = 3
	if hashBlocks(b) == ha {
		t.Fatal("expected different hash after version change")
	}
}
