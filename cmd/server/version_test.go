package main

import (
	"bytes"
	"runtime"
	"testing"
)

func TestVersionPrintsVersionRevisionAndGoVersion(t *testing.T) {
	defer func(v, r string) { version, revision = v, r }(version, revision)
	version, revision = "0.2.0", "abc123"

	var out bytes.Buffer
	printVersion(&out)
	want := "fetch-engine 0.2.0 (abc123, " + runtime.Version() + ")\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestVersionDefaultsToDevAndUnknown(t *testing.T) {
	var out bytes.Buffer
	printVersion(&out)
	want := "fetch-engine dev (unknown, " + runtime.Version() + ")\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestVersionFlagIsRecognizedOnlyAlone(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-version"}, true},
		{[]string{"--version"}, true},
		{nil, false},
		{[]string{"-listen", ":1"}, false},
		{[]string{"-version", "-listen", ":1"}, false},
	} {
		if got := isVersionFlag(tc.args); got != tc.want {
			t.Errorf("isVersionFlag(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
