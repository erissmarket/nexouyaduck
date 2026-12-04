package duckgo

import "testing"

func TestMapModelLegacyAliases(t *testing.T) {
	cases := map[string]string{
		"gpt-4o-mini":                 "gpt-5.4-mini",
		"gpt-3.5-turbo":               "gpt-5.4-mini",
		"gpt-4o":                      "gpt-5.6-terra",
		"o3-mini":                     "gpt-5.6-sol",
		"gpt-6-luna":                  "gpt-6-luna",
		"claude-3-haiku-20240307":     "claude-haiku-4-5",
		"claude-3-5-sonnet-latest":    "claude-sonnet-5-5",
		"claude-opus-4-1":             "claude-opus-5-5",
		"mistralai/Mixtral-8x7B":      "mistral-small-2603",
		"meta-llama/Llama-3.3-70B":    "tinfoil/gpt-oss-120b",
		"gemma-3-27b":                 "tinfoil/gemma4-31b",
		"gpt-5.6-terra":               "gpt-5.6-terra",
		"claude-sonnet-5-5":           "claude-sonnet-5-5",
		"unknown-model-xyz":           "gpt-5.4-mini",
		"":                            "gpt-5.4-mini",
	}
	for in, want := range cases {
		if got := MapModel(in); got != want {
			t.Errorf("MapModel(%q) = %q, want %q", in, got, want)
		}
	}
}
