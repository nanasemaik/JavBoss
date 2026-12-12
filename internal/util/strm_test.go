package util

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIdentifyStrmPriorityAndVersion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		folder      string
		filename    string
		target      string
		wantCode    string
		wantVersion string
	}{
		{"folder wins", "EYAN-047 title actor(2015-12-06)-C", "ABC-123.strm", "/v/DEF-456.mp4", "EYAN-047", "C"},
		{"filename next", "some folder", "ABC-123-C.strm", "/v/DEF-456.mp4", "ABC-123", "C"},
		{"target last", "some folder", "movie.strm", "https://example.com/v/DEF-456.mp4?token=x", "DEF-456", ""},
		{"original version", "ABC-123 title", "ABC-123.strm", "/v/ABC-123.mp4", "ABC-123", ""},
		{"chinese tag", "ABC-123 中字版", "ABC-123.strm", "/v/ABC-123.mp4", "ABC-123", "C"},
		{"no code", "holiday", "movie.strm", "/v/movie.mp4", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := IdentifyStrm(tc.folder, tc.filename, tc.target)
			if got.Code != tc.wantCode || got.Version != tc.wantVersion {
				t.Fatalf("IdentifyStrm = %+v, want code=%q version=%q", got, tc.wantCode, tc.wantVersion)
			}
		})
	}
}

func TestResolveStrmTarget(t *testing.T) {
	strmPath := filepath.Join(string(filepath.Separator), "library", "ABC-123", "ABC-123.strm")
	if got := ResolveStrmTarget(strmPath, "../videos/abc.mp4"); got != filepath.Join(string(filepath.Separator), "library", "videos", "abc.mp4") {
		t.Fatalf("relative target = %q", got)
	}
	if got := ResolveStrmTarget(strmPath, "https://example.com/a.mp4"); got != "https://example.com/a.mp4" {
		t.Fatalf("http target = %q", got)
	}
	if got := ResolveStrmTarget(strmPath, `H:\downloads\abc.mp4`); got != `H:\downloads\abc.mp4` && filepath.Separator != '\\' {
		t.Fatalf("windows target = %q", got)
	}
}

func TestReadStrmTargetAndFingerprint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ABC-123.strm")
	if err := os.WriteFile(path, []byte("\ufeff\n\"/videos/abc.mp4\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := ReadStrmTarget(path)
	if err != nil || target != "/videos/abc.mp4" {
		t.Fatalf("ReadStrmTarget = %q, %v", target, err)
	}
	id := StrmIdentity{Code: "ABC-123", Version: "C"}
	if fp := id.Fingerprint(1, "x/ABC-123.strm"); fp != "strm:ABC-123:C" {
		t.Fatalf("fingerprint = %q", fp)
	}
	code, version, ok := ParseStrmFingerprint("strm:ABC-123:C")
	if !ok || code != "ABC-123" || version != "C" {
		t.Fatalf("ParseStrmFingerprint = %q %q %v", code, version, ok)
	}
	if _, _, ok := ParseStrmFingerprint("regular-fingerprint"); ok {
		t.Fatal("regular fingerprint parsed as strm")
	}
}
