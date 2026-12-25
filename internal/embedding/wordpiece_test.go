package embedding

import (
	"slices"
	"strings"
	"testing"
)

func TestWordPiece(t *testing.T) {
	v, err := NewWordPiece([]byte("[UNK]\r\na\r\n##b\nc\n.\n中\n##cd\n##c\nd"), 9)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text    string
		limit   int
		unknown int32
		want    []int32
	}{
		{"áBcd.中C  d", 20, 0, []int32{1, 2, 6, 4, 5, 3, 8}},
		{"abdx c", 1, 0, []int32{0}},
		{"abdx c", 1, -1, []int32{3}},
		{"abcd", 2, 0, []int32{1, 2}},
		{"ab", 0, 0, nil},
		{"\n\t", 5, 0, nil},
		{"a" + strings.Repeat("b", 100), 200, 0, []int32{0}},
	} {
		if got := v.Encode(tc.text, tc.limit, tc.unknown); !slices.Equal(got, tc.want) {
			t.Errorf("Encode(%q, %d, %d) = %v, want %v", tc.text, tc.limit, tc.unknown, got, tc.want)
		}
	}
}

func TestWordPieceInvalidVocabulary(t *testing.T) {
	for _, data := range []string{"", "a\n", "a\nb\nc\n", "a\n\n"} {
		if _, err := NewWordPiece([]byte(data), 2); err == nil {
			t.Errorf("accepted invalid vocabulary %q", data)
		}
	}
}
