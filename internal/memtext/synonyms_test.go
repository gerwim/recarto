package memtext

import (
	"strings"
	"testing"
)

func TestExpandSynonymsBidirectional(t *testing.T) {
	got := strings.Join(expandSynonyms([]string{"cfg"}), " ")
	if !strings.Contains(got, "config") {
		t.Errorf("cfg should expand to config: %q", got)
	}
	got = strings.Join(expandSynonyms([]string{"config"}), " ")
	if !strings.Contains(got, "cfg") {
		t.Errorf("config should expand to cfg (bidirectional): %q", got)
	}
}
