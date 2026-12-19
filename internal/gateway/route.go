package gateway

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Request-target errors. Their text is fixed (never built from client input),
// so it is safe to return to the client.
var (
	errTargetForm   = errors.New("unsupported request target")
	errEmptySegment = errors.New("empty path segment")
	errPathChar     = errors.New("invalid character in path")
	errBadEscape    = errors.New("invalid percent-encoding")
	errEncodedSep   = errors.New("encoded path separator")
	errEncodedParam = errors.New("encoded path parameter delimiter")
	errNestedEscape = errors.New("nested percent-encoding")
	errBadUTF8      = errors.New("invalid UTF-8 in path")
	errControlChar  = errors.New("control character in path")
	errDotSegment   = errors.New("dot segment in path")
	errQueryChar    = errors.New("invalid character in query")
)

// target is a validated origin-form request target. The gateway never builds
// one from a cleaned or decoded path: it keeps the bytes the client sent so the
// upstream sees exactly what was validated.
type target struct {
	rawSegs  []string // path segments as received, still percent-encoded
	segs     []string // the same segments, percent-decoded exactly once
	rawQuery string   // everything after the first "?", verbatim
}

// parseTarget validates the raw request target (r.RequestURI) and rejects,
// rather than normalizes, anything that two parties could plausibly read
// differently. Each path segment is percent-decoded exactly once, and the
// decoded text must then be free of everything a second decoder, a framework or
// a file system could re-interpret (see decodeSegment). Query strings are
// checked for the inputs on which httputil.ReverseProxy would silently drop or
// re-encode them. This narrows disagreement between the gateway and an
// upstream; it cannot remove every difference in how upstream frameworks
// interpret a path (see ARCHITECTURE.md, "Residual differences").
func parseTarget(requestURI string) (target, error) {
	rawPath, rawQuery, _ := strings.Cut(requestURI, "?")
	if !strings.HasPrefix(rawPath, "/") {
		return target{}, errTargetForm
	}
	if err := checkQuery(rawQuery); err != nil {
		return target{}, err
	}
	rawSegs := strings.Split(rawPath[1:], "/")
	segs := make([]string, len(rawSegs))
	for i, raw := range rawSegs {
		// "/a/" ends in one empty segment (trailing slash); "/a//b" does not.
		if raw == "" && i != len(rawSegs)-1 {
			return target{}, errEmptySegment
		}
		seg, err := decodeSegment(raw)
		if err != nil {
			return target{}, err
		}
		segs[i] = seg
	}
	return target{rawSegs: rawSegs, segs: segs, rawQuery: rawQuery}, nil
}

// decodeSegment returns the segment percent-decoded exactly once, or an error.
//
// Policy, in order:
//  1. The raw text may only contain unreserved characters, sub-delimiters
//     except ";", ":" "@" and well-formed %XX escapes (no raw "\", ";", spaces,
//     "#", "|", brackets or non-ASCII bytes).
//  2. After decoding the text must be valid UTF-8, which also rules out overlong
//     forms such as %C0%AF ("/").
//  3. It must not be "." or "..".
//  4. It must not contain "/", "\" or ";" (so %2f, %5c and %3b are rejected
//     just like their raw forms), nor any control character (C0, DEL, C1).
//  5. It must not contain a well-formed %XX escape. A literal "%" can only
//     arrive as %25, so this rejects every nested encoding (%252f, %252e%252e,
//     %2541, %25252f, ...) at any depth: a second decoder would otherwise turn
//     it into a separator, dot segment or other prohibited character.
//
// A literal percent sign therefore stays supported when it is not followed by
// two hex digits: "100%25" decodes to "100%" and is accepted, "50%25off" is
// accepted, but "%2541" (decodes to "%41") and "50%25ab" (decodes to "50%ab")
// are not.
func decodeSegment(raw string) (string, error) {
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '%':
			if i+2 >= len(raw) || !isHex(raw[i+1]) || !isHex(raw[i+2]) {
				return "", errBadEscape
			}
			i += 2
		case !isPathByte(c):
			return "", errPathChar
		}
	}
	seg, err := url.PathUnescape(raw)
	if err != nil {
		return "", errBadEscape
	}
	if !utf8.ValidString(seg) {
		return "", errBadUTF8
	}
	if seg == "." || seg == ".." {
		return "", errDotSegment
	}
	for _, r := range seg {
		switch {
		case r == '/' || r == '\\':
			return "", errEncodedSep
		case r == ';':
			return "", errEncodedParam
		case unicode.IsControl(r):
			return "", errControlChar
		}
	}
	for i := 0; i+2 < len(seg); i++ {
		if seg[i] == '%' && isHex(seg[i+1]) && isHex(seg[i+2]) {
			return "", errNestedEscape
		}
	}
	return seg, nil
}

// isPathByte reports whether c may appear unencoded in a path segment: RFC 3986
// pchar minus ";" (path parameters such as "..;/" are read as dot segments by
// some servers). "%" is handled by the caller; "\" and bytes >= 0x80 are not allowed.
func isPathByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-._~!$&'()*+,=:@", c) >= 0
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// checkQuery lets a query through byte-for-byte or rejects it. It refuses the
// inputs on which ReverseProxy would rewrite the query: ";" and bad escapes.
func checkQuery(q string) error {
	for i := 0; i < len(q); i++ {
		switch c := q[i]; {
		case c == '%':
			if i+2 >= len(q) || !isHex(q[i+1]) || !isHex(q[i+2]) {
				return errBadEscape
			}
			i += 2
		case c <= 0x20 || c >= 0x7f || c == '#' || c == ';':
			return errQueryChar
		}
	}
	return nil
}

// hasPrefix reports whether segs starts with prefix, segment by segment, so
// /api/users matches /api/users/42 but not /api/usersabc.
func hasPrefix(segs, prefix []string) bool {
	if len(prefix) > len(segs) {
		return false
	}
	for i, p := range prefix {
		if segs[i] != p {
			return false
		}
	}
	return true
}

// forwardPath returns the path to send upstream, raw (as the client wrote it)
// and decoded. With strip, the first n segments (the matched prefix) are removed
// and the result always starts with "/".
func (t target) forwardPath(strip bool, n int) (raw, decoded string) {
	rawSegs, segs := t.rawSegs, t.segs
	if strip {
		rawSegs, segs = rawSegs[n:], segs[n:]
	}
	return "/" + strings.Join(rawSegs, "/"), "/" + strings.Join(segs, "/")
}
