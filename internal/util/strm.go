package util

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// IsStrmPath reports whether path names a .strm link file.
func IsStrmPath(p string) bool {
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(p)), ".strm")
}

// ReadStrmTarget returns the first non-empty line of a .strm file, which by
// convention holds the video address. A UTF-8 BOM and surrounding quotes are
// stripped.
func ReadStrmTarget(strmPath string) (string, error) {
	data, err := os.ReadFile(strmPath)
	if err != nil {
		return "", fmt.Errorf("read strm file: %w", err)
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.Trim(line, "\"'"))
		if line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("strm file %s is empty", filepath.Base(strmPath))
}

// IsHTTPURL reports whether target is an http(s) URL.
func IsHTTPURL(target string) bool {
	u, err := url.Parse(strings.TrimSpace(target))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// ResolveStrmTarget turns a raw .strm address into a playable target.
// http(s) URLs pass through. Local paths are cleaned; relative paths are
// resolved against the folder containing the .strm file. Windows drive and
// UNC paths are preserved as-is when they cannot be cleaned on this OS.
func ResolveStrmTarget(strmPath, target string) string {
	target = strings.TrimSpace(target)
	if target == "" || IsHTTPURL(target) {
		return target
	}
	// Windows absolute (C:\... or C:/...) and UNC (\\server\share) paths:
	// keep them verbatim on non-Windows hosts, clean separators on Windows.
	if isWindowsAbsPath(target) {
		if filepath.Separator == '\\' {
			return filepath.Clean(target)
		}
		return target
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	base := filepath.Dir(strmPath)
	return filepath.Clean(filepath.Join(base, filepath.FromSlash(target)))
}

func isWindowsAbsPath(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// StrmTargetFilename returns the base name of a .strm target for code
// extraction, handling URLs and both path separators.
func StrmTargetFilename(target string) string {
	target = strings.TrimSpace(target)
	if IsHTTPURL(target) {
		if u, err := url.Parse(target); err == nil {
			return path.Base(u.Path)
		}
	}
	normalized := strings.ReplaceAll(target, "\\", "/")
	return path.Base(normalized)
}

// Chinese-subtitled markers: a trailing -C/-CH style suffix (the confirmed
// convention, e.g. "EYAN-047 ... (2015-12-06)-C" or "EYAN-047-C.strm"), or an
// explicit 中字/中文版/字幕版 tag anywhere in the name.
var strmChineseSubRe = regexp.MustCompile(`(?i)(?:[-_](?:c|ch|chs|cht)$|[-_](?:c|ch)[-_ .)\]]|中字|中文版|字幕版)`)

// StrmVersionLabel returns "C" for Chinese-subtitled versions (the -C suffix
// convention and common variants) and "" for the original version. Names are
// checked in order; the first marker wins.
func StrmVersionLabel(names ...string) string {
	for _, name := range names {
		base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
		if strmChineseSubRe.MatchString(base) {
			return "C"
		}
	}
	return ""
}

// StrmIdentity is the code+version identity of a .strm entry.
type StrmIdentity struct {
	Code    string // JAV code, may be empty when unrecognized
	Version string // "C" for Chinese-subtitled, "" otherwise
}

// IdentifyStrm resolves code and version with the confirmed priority:
// folder name, then .strm filename, then the target address filename.
func IdentifyStrm(folderName, strmFilename, target string) StrmIdentity {
	code := ""
	for _, candidate := range []string{folderName, strmFilename, StrmTargetFilename(target)} {
		if codes := ExtractCodeFromName(candidate); len(codes) > 0 {
			code = codes[0]
			break
		}
	}
	version := StrmVersionLabel(folderName, strmFilename, StrmTargetFilename(target))
	return StrmIdentity{Code: code, Version: version}
}

// Fingerprint returns the stable Video fingerprint for a .strm entry.
// Identity is code+version so moving or renaming keeps tags and play
// history, and duplicates of the same version merge into one video.
// Entries without a recognized code fall back to a path-based identity.
func (id StrmIdentity) Fingerprint(directoryID int64, relativePath string) string {
	if id.Code != "" {
		if id.Version != "" {
			return "strm:" + strings.ToUpper(id.Code) + ":" + id.Version
		}
		return "strm:" + strings.ToUpper(id.Code)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", directoryID, relativePath)))
	return "strm:path:" + hex.EncodeToString(sum[:8])
}

// ParseStrmFingerprint extracts code and version from a strm fingerprint.
// ok is false for non-strm fingerprints.
func ParseStrmFingerprint(fingerprint string) (code, version string, ok bool) {
	rest, found := strings.CutPrefix(fingerprint, "strm:")
	if !found {
		return "", "", false
	}
	if strings.HasPrefix(rest, "path:") {
		return "", "", true
	}
	parts := strings.Split(rest, ":")
	code = parts[0]
	if len(parts) > 1 {
		version = parts[1]
	}
	return code, version, true
}

// IsStrmFingerprint reports whether a video fingerprint belongs to a .strm entry.
func IsStrmFingerprint(fingerprint string) bool {
	_, _, ok := ParseStrmFingerprint(fingerprint)
	return ok
}
