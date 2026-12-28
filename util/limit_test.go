package util

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFixedLimiter_AllowValueReset(t *testing.T) {
	l := NewFixedLimiter(10)
	require.True(t, l.AllowN(5))
	require.Equal(t, int64(5), l.Value())

	require.True(t, l.AllowN(5))
	require.Equal(t, int64(10), l.Value())

	require.False(t, l.Allow())
	require.Equal(t, int64(10), l.Value())

	l.Reset()
	require.Equal(t, int64(0), l.Value())
	require.True(t, l.Allow())
	require.True(t, l.AllowN(9))
	require.False(t, l.Allow())
}

func TestFixedLimiter_AddSub(t *testing.T) {
	l := NewFixedLimiter(10)
	l.AllowN(5)
	if l.value != 5 {
		t.Fatalf("expected value to be %d, got %d", 5, l.value)
	}
	l.AllowN(-2)
	if l.value != 3 {
		t.Fatalf("expected value to be %d, got %d", 7, l.value)
	}
}

func TestFixedLimiter_AllowNBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name            string
		limit, value, n int64
		wantAllowed     bool
		wantValue       int64
	}{
		{"overflow", 100, 10, math.MaxInt64, false, 10},
		{"exact max", math.MaxInt64, math.MaxInt64 - 5, 5, true, math.MaxInt64},
		{"past max", math.MaxInt64, math.MaxInt64 - 5, 6, false, math.MaxInt64 - 5},
		{"zero limit", 0, 0, math.MaxInt64, false, 0},
		{"negative limit", -10, -20, math.MaxInt64, false, -20},
		{"exact negative limit", -1, math.MinInt64, math.MaxInt64, true, -1},
		{"minimum limit", math.MinInt64, math.MinInt64, 1, false, math.MinInt64},
		{"overflow to minimum limit", math.MinInt64, math.MaxInt64, 1, false, math.MaxInt64},
		{"underflow", math.MaxInt64, math.MinInt64, -1, false, math.MinInt64},
		{"minimum delta underflow", math.MaxInt64, -1, math.MinInt64, false, -1},
		{"exact min", math.MinInt64, 0, math.MinInt64, true, math.MinInt64},
		{"still above limit", -10, 0, -5, false, 0},
		{"zero below limit", 10, 5, 0, true, 5},
		{"zero at limit", 10, 10, 0, true, 10},
		{"zero above limit", 10, 11, 0, false, 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := NewFixedLimiterWithValue(tc.limit, tc.value)
			allowed := l.AllowN(tc.n)
			if value := l.Value(); allowed != tc.wantAllowed || value != tc.wantValue {
				t.Errorf("AllowN(%d) = %t, value = %d, want %t, %d", tc.n, allowed, value, tc.wantAllowed, tc.wantValue)
			}
		})
	}
}

func TestFixedLimiter_MaxInt64Rollback(t *testing.T) {
	l := NewFixedLimiter(math.MaxInt64)
	require.True(t, l.AllowN(math.MaxInt64))
	require.False(t, l.AllowN(1))
	require.Equal(t, int64(math.MaxInt64), l.Value())
	require.True(t, l.AllowN(-math.MaxInt64))
	require.Zero(t, l.Value())
}

func TestFixedLimiter_Concurrent(t *testing.T) {
	l := NewFixedLimiterWithValue(math.MaxInt64, math.MaxInt64-1)
	const workers = 16
	results := make(chan bool, workers)
	for range workers {
		go func() { results <- l.Allow() }()
	}
	allowed := 0
	for range workers {
		if <-results {
			allowed++
		}
	}
	require.Equal(t, 1, allowed)
	require.Equal(t, int64(math.MaxInt64), l.Value())
}

func TestLimitWriter_WriteNoLimiter(t *testing.T) {
	var buf bytes.Buffer
	lw := NewLimitWriter(&buf)
	if _, err := lw.Write(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := lw.Write(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 11 {
		t.Fatalf("expected buffer length to be %d, got %d", 11, buf.Len())
	}
}

func TestLimitWriter_WriteOneLimiter(t *testing.T) {
	var buf bytes.Buffer
	l := NewFixedLimiter(10)
	lw := NewLimitWriter(&buf, l)
	if _, err := lw.Write(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := lw.Write(make([]byte, 1)); err != ErrLimitReached {
		t.Fatalf("expected ErrLimitReached, got %#v", err)
	}
	if buf.Len() != 10 {
		t.Fatalf("expected buffer length to be %d, got %d", 10, buf.Len())
	}
	if l.value != 10 {
		t.Fatalf("expected limiter value to be %d, got %d", 10, l.value)
	}
}

func TestLimitWriter_WriteTwoLimiters(t *testing.T) {
	var buf bytes.Buffer
	l1 := NewFixedLimiter(11)
	l2 := NewFixedLimiter(9)
	lw := NewLimitWriter(&buf, l1, l2)
	if _, err := lw.Write(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if _, err := lw.Write(make([]byte, 2)); err != ErrLimitReached {
		t.Fatalf("expected ErrLimitReached, got %#v", err)
	}
	if buf.Len() != 8 {
		t.Fatalf("expected buffer length to be %d, got %d", 8, buf.Len())
	}
	if l1.value != 8 {
		t.Fatalf("expected limiter 1 value to be %d, got %d", 8, l1.value)
	}
	if l2.value != 8 {
		t.Fatalf("expected limiter 2 value to be %d, got %d", 8, l2.value)
	}
}

func TestLimitWriter_WriteTwoDifferentLimiters(t *testing.T) {
	var buf bytes.Buffer
	l1 := NewFixedLimiter(32)
	l2 := NewFixedLimiter(8)
	lw := NewLimitWriter(&buf, l1, l2)
	_, err := lw.Write(make([]byte, 8))
	require.Nil(t, err)
	_, err = lw.Write(make([]byte, 4))
	require.Equal(t, ErrLimitReached, err)
	require.Equal(t, int64(8), l1.Value()) // Reverted the 4 the second limiter rejected
}

func TestCountingReader_Total(t *testing.T) {
	cr := NewCountingReader(strings.NewReader("hello world"))
	buf := make([]byte, 5)

	n, err := cr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 5, n)
	require.Equal(t, int64(5), cr.Total())

	n, err = cr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 5, n)
	require.Equal(t, int64(10), cr.Total())

	n, err = cr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, int64(11), cr.Total())

	_, err = cr.Read(buf)
	require.Equal(t, io.EOF, err)
	require.Equal(t, int64(11), cr.Total())
}

func TestCountingReader_Empty(t *testing.T) {
	cr := NewCountingReader(strings.NewReader(""))
	require.Equal(t, int64(0), cr.Total())

	_, err := cr.Read(make([]byte, 10))
	require.Equal(t, io.EOF, err)
	require.Equal(t, int64(0), cr.Total())
}

func TestLimitReader_ReadNoLimiter(t *testing.T) {
	lr := NewLimitReader(strings.NewReader("hello"))
	data, err := io.ReadAll(lr)
	require.Nil(t, err)
	require.Equal(t, "hello", string(data))
}

func TestLimitReader_ReadOneLimiter(t *testing.T) {
	l := NewFixedLimiter(10)
	lr := NewLimitReader(strings.NewReader("hello world!"), l)

	buf := make([]byte, 5)
	n, err := lr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 5, n)
	require.Equal(t, int64(5), l.Value())

	n, err = lr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 5, n)
	require.Equal(t, int64(10), l.Value())

	_, err = lr.Read(buf)
	require.Equal(t, ErrLimitReached, err)
}

func TestLimitReader_ReadTwoLimiters(t *testing.T) {
	l1 := NewFixedLimiter(11)
	l2 := NewFixedLimiter(8)
	lr := NewLimitReader(strings.NewReader("hello world!"), l1, l2)

	buf := make([]byte, 5)
	n, err := lr.Read(buf)
	require.Nil(t, err)
	require.Equal(t, 5, n)

	// Second read: l2 (limit 8) should reject 5 more bytes
	_, err = lr.Read(buf)
	require.Equal(t, ErrLimitReached, err)
	// l1 should have been reverted
	require.Equal(t, int64(5), l1.Value())
	require.Equal(t, int64(5), l2.Value())
}

func TestLimitReader_ReadAll(t *testing.T) {
	l := NewFixedLimiter(100)
	lr := NewLimitReader(strings.NewReader("hello"), l)
	data, err := io.ReadAll(lr)
	require.Nil(t, err)
	require.Equal(t, "hello", string(data))
	require.Equal(t, int64(5), l.Value())
}

func TestLimitReader_ReadExactLimit(t *testing.T) {
	l := NewFixedLimiter(5)
	lr := NewLimitReader(bytes.NewReader(make([]byte, 5)), l)
	data, err := io.ReadAll(lr)
	require.Nil(t, err)
	require.Equal(t, 5, len(data))
	require.Equal(t, int64(5), l.Value())
}
