package lobsterdb

import (
	"crypto/sha256"
	"encoding/hex"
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

// isHash accepts only the form of the server for a SHA-256.
func isHash(text string) bool {
	return len(text) == 2*sha256.Size && strings.Trim(text, "0123456789abcdef") == ""
}

// addTo puts the comparison into the call of an upload. The hash goes only into a header.
func (e ExpectedFile) addTo(upload *call) error {
	switch {
	case e.isNone:
		upload.query.Set("expected", "null")
	case e.hash != nil && isHash(*e.hash):
		upload.query.Set("expected", "sha256")
		upload.fileHash = *e.hash
	default:
		return refuse("the expected file needs a SHA-256 of 64 small hexadecimal digits, or ExpectNoFile")
	}
	return nil
}

// checkedHash returns the hash in the header of a download, or nothing when there is no header.
func checkedHash(got answer) (string, *Error) {
	values := got.header["Lobster-File-Sha256"]
	if len(values) == 0 {
		return "", nil
	}
	if len(values) > 1 || !isHash(values[0]) {
		return "", protocolError("download", "the answer has no valid hash of the file")
	}
	if hash := sha256.Sum256(got.body); hex.EncodeToString(hash[:]) != values[0] {
		failed := protocolError("download", "the content of the file does not have the hash that the server sent")
		failed.Code = codeWrongFile
		return "", failed
	}
	return values[0], nil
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
