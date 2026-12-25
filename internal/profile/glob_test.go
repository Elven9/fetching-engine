package profile

import "testing"

func TestSingleStarMatchesWithinOneSegment(t *testing.T) {
	if !MatchPath("/api/*", "/api/quote") {
		t.Error("/api/* should match /api/quote")
	}
	if MatchPath("/api/*", "/api/v1/quote") {
		t.Error("/api/* should not match /api/v1/quote")
	}
	if !MatchPath("/api/*.json", "/api/a.json") {
		t.Error("/api/*.json should match /api/a.json")
	}
}

func TestDoubleStarMatchesAcrossSegments(t *testing.T) {
	for _, p := range []string{"/api/v1/quote", "/api/x", "/api/"} {
		if !MatchPath("/api/**", p) {
			t.Errorf("/api/** should match %s", p)
		}
	}
	if MatchPath("/api/**", "/other/x") {
		t.Error("/api/** should not match /other/x")
	}
	if !MatchPath("/**/data", "/a/b/data") {
		t.Error("/**/data should match /a/b/data")
	}
}

func TestPathGlobMatchIsCaseSensitive(t *testing.T) {
	if MatchPath("/API/*", "/api/x") {
		t.Error("match should be case-sensitive")
	}
}

func TestInvalidPathGlobsAreRejected(t *testing.T) {
	for _, p := range []string{"", "api/*", "/a/***"} {
		if ValidatePathGlob(p) == nil {
			t.Errorf("ValidatePathGlob(%q) = nil, want error", p)
		}
	}
	if err := ValidatePathGlob("/api/**"); err != nil {
		t.Errorf("ValidatePathGlob(/api/**) = %v", err)
	}
}

func TestWildcardMatchesAnyRunIncludingSlashes(t *testing.T) {
	p := "https://mops.twse.com.tw/login*"
	if !MatchWildcard(p, "https://mops.twse.com.tw/login?next=/a/b") {
		t.Error("login* should match a login URL with a query")
	}
	if MatchWildcard(p, "https://mops.twse.com.tw/home") {
		t.Error("login* should not match /home")
	}
}
