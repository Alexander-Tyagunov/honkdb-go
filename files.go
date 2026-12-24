package lobsterdb

import (
	"fmt"
	"mime"
	"net/http"
	"strings"
	"unicode"
)

// isFileName refuses names that could be a path when somebody saves the file.
func isFileName(name string) bool {
	return isPlain(name) && !strings.ContainsAny(name, `/\:`) && strings.Trim(name, " .") != ""
}

// isNewFileName also refuses characters that nobody sees and those that change the direction of the text:
// they can hide the real ending of a name. An old file can have such a name, so a download permits it.
func isNewFileName(name string) bool {
	return isFileName(name) &&
		strings.IndexFunc(name, func(c rune) bool { return unicode.In(c, unicode.Cf, unicode.Zl, unicode.Zp) }) < 0
}

// encodeFileName returns the value for the header Lobster-File-Name.
func encodeFileName(name string) string {
	var out strings.Builder
	for _, c := range []byte(name) {
		if isUnreserved(c) {
			out.WriteByte(c)
		} else {
			_, _ = fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

func isUnreserved(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0
}

// downloadName returns the encoded name in Content-Disposition, or nothing when the header does not have
// exactly the form of the server.
func downloadName(header http.Header) string {
	values := header["Content-Disposition"]
	if len(values) != 1 {
		return ""
	}
	name, ok := strings.CutPrefix(values[0], "attachment; filename*=UTF-8''")
	for _, c := range []byte(name) {
		ok = ok && (isUnreserved(c) && c != '~' || c == '%')
	}
	if !ok {
		return ""
	}
	return name
}

// isMediaType accepts a type such as "text/plain; charset=utf-8".
func isMediaType(text string) bool {
	for _, c := range []byte(text) {
		if c < ' ' || c > '~' {
			return false
		}
	}
	kind, _, err := mime.ParseMediaType(text)
	return err == nil && strings.Contains(kind, "/") && len(text) <= maxName
}
