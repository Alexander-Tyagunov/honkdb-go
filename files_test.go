package lobsterdb

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// billHash is the SHA-256 of "24.50 EUR\n".
var billHash = hashOf("24.50 EUR\n")

func hashOf(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// wrongHashes have another form than the hash of the server.
var wrongHashes = []string{
	"", "null", strings.ToUpper(hashOf("a")), hashOf("a")[1:], hashOf("a") + "0", " " + hashOf("a")[1:], hashOf("a")[1:] + "g",
	"sha256:" + hashOf("a"),
}

func TestFileHash_InAValue(t *testing.T) {
	result := func(hash string) (any, error) {
		got, err := decodeResult([]byte(`{"columns":["a"],"types":["file"],"rows":[[{"name":"a","type":"b","size":1` + hash +
			`}]],"stats":{"rows":1,"truncated":false}}`))
		if err != nil {
			return nil, err
		}
		return got.Rows[0][0], nil
	}
	hash := hashOf("a")
	for member, want := range map[string]string{"": "", `,"sha256":"` + hash + `"`: hash} {
		got, err := result(member)
		if err != nil || got != (FileInfo{"a", "b", 1, want}) {
			t.Errorf("%s: %v", member, err)
		}
		text, err := json.Marshal(got)
		if want := `{"name":"a","type":"b","size":1` + member + `}`; err != nil || string(text) != want {
			t.Errorf("JSON %s, %v", text, err)
		}
	}
	wrong := []string{"null", "1", "[]", "{}"}
	for _, text := range wrongHashes {
		wrong = append(wrong, `"`+text+`"`)
	}
	for _, value := range wrong {
		_, err := result(`,"sha256":` + value)
		checkError(t, value, err, ErrProtocol)
	}
}

func TestFileHash_OfADownload(t *testing.T) {
	const content = "content of the file"
	var hashes []string
	addresses := map[string]bool{}
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		addresses[r.RemoteAddr] = true
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Type", typeFile)
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''a.txt")
		w.Header()["Lobster-File-Sha256"] = hashes
		_, _ = io.WriteString(w, content)
	})
	client := newClient(t, server.URL)
	place := FilePlace{"c", 1, "f"}
	// The header is not a reason to close the connection.
	for _, hashes = range [][]string{{hashOf(content)}, {hashOf(content)}, nil, {hashOf(content)}} {
		file, err := client.DownloadFile(t.Context(), place)
		if err != nil || string(file.Content) != content || file.SHA256 != strings.Join(hashes, "") {
			t.Errorf("%q: %v", hashes, err)
		}
	}
	if len(addresses) != 1 {
		t.Errorf("the client used %d connections", len(addresses))
	}
	hashes = []string{hashOf(content + "a")}
	_, err := client.DownloadFile(t.Context(), place)
	checkCode(t, "another content", err, ErrProtocol, "file_hash_mismatch")
	if err == nil || strings.Contains(err.Error(), hashes[0]) || strings.Contains(err.Error(), hashOf(content)) {
		t.Errorf("the error has a hash: %v", err)
	}
	hashes = []string{hashOf(content), hashOf(content)}
	_, err = client.DownloadFile(t.Context(), place)
	checkCode(t, "two hashes", err, ErrProtocol, "")
	for _, wrong := range wrongHashes {
		if strings.HasPrefix(wrong, " ") {
			continue // HTTP removes the space, and then the hash is too short.
		}
		hashes = []string{wrong}
		_, err = client.DownloadFile(t.Context(), place)
		checkCode(t, wrong, err, ErrProtocol, "")
	}
}

func TestExpectedFile(t *testing.T) {
	var mu sync.Mutex // A lost answer does not order the server before the test.
	var got []*http.Request
	status, body := 200, `{"committed":true,"change":3}`
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		if status != 200 {
			w.Header().Set("Lobster-Api-Version", "1")
			w.WriteHeader(status)
		}
		answerJSON(w, body)
	})
	client := newClient(t, server.URL, WithWriteKeys(true))
	place, file, hash := FilePlace{"c", 1, "f"}, NewFile{Name: "a"}, hashOf("a")
	upload := func(expected ExpectedFile) (int64, error) {
		return client.UploadFileExpecting(t.Context(), place, file, expected)
	}
	for _, test := range []struct {
		upload     func() (int64, error)
		mode, hash string
	}{
		{func() (int64, error) { return client.UploadFile(t.Context(), place, file) }, "", ""},
		{func() (int64, error) { return upload(ExpectNoFile()) }, "null", ""},
		{func() (int64, error) { return upload(ExpectFile(hash)) }, "sha256", hash},
	} {
		got = nil
		change, err := test.upload()
		if err != nil || change != 3 || len(got) != 1 {
			t.Fatalf("%v, %d requests", err, len(got))
		}
		if mode := got[0].URL.Query()["expected"]; strings.Join(mode, ",") != test.mode || strings.Contains(got[0].URL.String(), hash) {
			t.Errorf("the address is %s", got[0].URL)
		}
		if header := got[0].Header["Lobster-File-Expected"]; strings.Join(header, ",") != test.hash || len(header) > 1 {
			t.Errorf("the header is %q", header)
		}
	}
	got = nil
	_, err := upload(ExpectedFile{})
	checkError(t, "the zero value", err, ErrRequest)
	for _, wrong := range wrongHashes {
		_, err = upload(ExpectFile(wrong))
		checkError(t, "wrong hash", err, ErrRequest)
	}
	if len(got) != 0 {
		t.Error("a wrong hash was sent")
	}
	status = 0
	_, err = upload(ExpectFile(hash))
	checkError(t, "lost answer", err, ErrUnknownOutcome)
	mu.Lock()
	if len(got) != 1 || strings.Contains(err.Error(), hash) {
		t.Errorf("the upload was sent %d times: %v", len(got), err)
	}
	status, body = 409, `{"error":{"code":"record_changed","message":"a"}}`
	mu.Unlock()
	_, err = upload(ExpectFile(hash))
	checkCode(t, "another file", err, ErrRecordChanged, "record_changed")
}

func TestServer_ExpectedFile(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "admin")
	if _, err := client.Write(t.Context(), []Change{newProducts(), Insert("products", Record{"n": 1})}, nil); err != nil {
		t.Fatal(err)
	}
	place := FilePlace{"products", 1, "manual"}
	upload := func(text string, expected ExpectedFile) error {
		_, err := client.UploadFileExpecting(t.Context(), place, NewFile{Name: "a.txt", Content: []byte(text)}, expected)
		return err
	}
	checkError(t, "no file is there", upload("a", ExpectFile(hashOf("a"))), ErrRecordChanged)
	if err := upload("a", ExpectNoFile()); err != nil {
		t.Fatal(err)
	}
	checkError(t, "a file is there", upload("b", ExpectNoFile()), ErrRecordChanged)
	checkError(t, "another file is there", upload("b", ExpectFile(hashOf("b"))), ErrRecordChanged)
	file, err := client.DownloadFile(t.Context(), place)
	if err != nil || file.SHA256 != hashOf("a") {
		t.Fatalf("download: %v, %v", file, err)
	}
	if err = upload("b", ExpectFile(file.SHA256)); err != nil {
		t.Fatal(err)
	}
	result, err := client.Query(t.Context(), Query{Text: "products | select manual"})
	if err != nil {
		t.Fatal(err)
	}
	info, _ := result.Rows[0][0].(FileInfo)
	if info.SHA256 != hashOf("b") {
		t.Errorf("query: %v", info)
	}
	remove := Update("products", 1, Record{"manual": nil})
	_, err = client.Write(t.Context(), []Change{remove.Expect(Record{"manual": file.SHA256})}, nil)
	checkError(t, "remove another file", err, ErrRecordChanged)
	if _, err = client.Write(t.Context(), []Change{remove.Expect(Record{"manual": info.SHA256})}, nil); err != nil {
		t.Error(err)
	}
	if _, err = client.Write(t.Context(), []Change{Delete("products", 1).Expect(Record{"manual": nil})}, nil); err != nil {
		t.Error(err)
	}
}

// BenchmarkDownloadHash shows the time for the hash of the largest file.
func BenchmarkDownloadHash(b *testing.B) {
	content := make([]byte, 25<<20)
	recorder := httptest.NewRecorder()
	recorder.Header().Set("Lobster-File-Sha256", hashOf(string(content)))
	got := answer{header: recorder.Header(), body: content}
	b.SetBytes(int64(len(content)))
	for b.Loop() {
		if _, err := checkedHash(got); err != nil {
			b.Fatal(err)
		}
	}
}
