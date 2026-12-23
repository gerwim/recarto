package grammar

import "testing"

func TestFlowRequiresLeadingPragma(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"// @flow\nlet x: number", true},
		{"\ufeff#!/usr/bin/env node\n/** License */\n/* @flow strict-local */\nexport const x = 1", true},
		{"/* @noflow */\n/* @flow */", false},
		{"const text = '@flow'", false},
		{"/* @flower */\nlet x", false},
		{"// another comment\nfunction f(){}\n// @flow", false},
		{"/* @flow", false},
	} {
		if got := flowFile("javascript", []byte(tc.text)); got != tc.want {
			t.Errorf("pragma in %q: got %v", tc.text, got)
		}
		if flowFile("typescript", []byte(tc.text)) {
			t.Fatal("switched a typed file")
		}
	}
}
