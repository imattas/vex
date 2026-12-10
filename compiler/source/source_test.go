package source

import "testing"

func TestLineColumnUsesByteOffsetsAcrossCRLFAndUTF8(t *testing.T) {
	file := New("lines.vx", []byte("aé\r\nx"))
	cases := []struct {
		offset, line, column int
	}{
		{offset: 0, line: 1, column: 1},
		{offset: 1, line: 1, column: 2},
		{offset: 3, line: 1, column: 4},
		{offset: 5, line: 2, column: 1},
		{offset: 6, line: 2, column: 2},
	}
	for _, test := range cases {
		line, column := file.LineColumn(test.offset)
		if line != test.line || column != test.column {
			t.Errorf("LineColumn(%d) = (%d,%d), want (%d,%d)", test.offset, line, column, test.line, test.column)
		}
	}
}

func TestLineColumnTreatsBareCRAsARecoveryBoundary(t *testing.T) {
	file := New("bare-cr.vx", []byte("one\rtwo\r\nthree"))
	for _, test := range []struct{ offset, line, column int }{
		{offset: 0, line: 1, column: 1},
		{offset: 4, line: 2, column: 1},
		{offset: 9, line: 3, column: 1},
	} {
		line, column := file.LineColumn(test.offset)
		if line != test.line || column != test.column {
			t.Errorf("LineColumn(%d) = (%d,%d), want (%d,%d)", test.offset, line, column, test.line, test.column)
		}
	}
}

func TestSpanPreservesHalfOpenByteRange(t *testing.T) {
	file := New("range.vx", []byte("aéz"))
	span := file.Span(1, 3)
	if span.File != file.Name || string(file.Text[span.Start:span.End]) != "é" {
		t.Fatalf("span = %+v selects %q, want the two-byte half-open range for é", span, file.Text[span.Start:span.End])
	}
}
