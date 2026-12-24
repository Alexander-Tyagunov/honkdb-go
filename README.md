# LobsterDB for Go

A client for a [LobsterDB server](https://github.com/Alexander-Tyagunov/LobsterDB/blob/main/docs/server.md). It uses only the standard library.

Use Go 1.26.12 or a later 1.26, or Go 1.27.5 or later. Earlier versions have known vulnerabilities in packages that this
client uses, for example GO-2026-7049 in `net/http` and GO-2026-7038 in `encoding/json` (1.27 only). The current list is
at <https://pkg.go.dev/vuln/>.

There is no release yet, and the names can change until then. It follows version 1 of the
[API contract](https://github.com/Alexander-Tyagunov/LobsterDB/blob/main/docs/api/README.md), and it refuses the answers of an older server.

All examples work with the demo shop. `lobster demo shop.lobster` makes it, and the
[server documentation](https://github.com/Alexander-Tyagunov/LobsterDB/blob/main/docs/server.md) tells how to start a server with it.

## Query

Make a token with the role `read`, and put it into the variable `LOBSTER_TOKEN` from your secret store. The client
does not read the variable itself.

```go
db, err := lobsterdb.New("http://127.0.0.1:7600", os.Getenv("LOBSTER_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
least, err := lobsterdb.ParseDecimal("5.00")
if err != nil {
	log.Fatal(err)
}
result, err := db.Query(context.Background(), lobsterdb.Query{
	Text:   "products | where price > $least | sort -price | select name, price",
	Params: map[string]any{"least": least},
})
if err != nil {
	log.Fatal(err)
}
for _, row := range result.Rows {
	fmt.Println(row[0], row[1])
}
```

Give each value in `Params`, and never put one into `Text`. The server puts it in the place of its `$name` after it
has read the query, so a value cannot change the query.

`result.Records()` gives maps from the name of a column to its value. `result.Stats.Truncated` is true when the limit
of rows removed some. `result.RequestID` finds the call in the log of the server.

## Values

| Type of LobsterDB | In a result and a record | For a field in `Params` |
| --- | --- | --- |
| `string`, `choice` | `string` | `string`, or `Choice("new")` |
| `bool` | `bool` | `bool` |
| `int` | `int64` | each integer of Go |
| `float` | `float64` | `float64` |
| `decimal` | `Decimal` | `Decimal` |
| `money EUR` | `Decimal`. The currency is in `result.Types` | `Money("EUR", amount)` |
| `link customers` | `int64`, the id | `Link("customers", id)` |
| `date` | `Date` | `Date` |
| `timestamp` | `time.Time`, in UTC | `time.Time` |
| `appointment` | `Appointment` | `Appointment` |
| `file` | `FileInfo`. `NewFile` in a write | not possible |
| `json` | `json.RawMessage` | not possible |
| no value | `nil` | `nil` |

`Decimal` and `int64` keep each digit. Do not make a `float64` from an amount of money. For `in $name`, give a
`[]any`, `[]string` or `[]int64`.

## Write

All changes of one call are saved, or none. This needs a token with the role `write`.

**Warning: this example changes product 1 and deletes item 1.** Try it with the demo shop.

```go
db, err := lobsterdb.New("http://127.0.0.1:7600", os.Getenv("LOBSTER_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this changes product 1 and deletes item 1. Try it with the demo shop.
price, err := lobsterdb.ParseDecimal("24.50")
if err != nil {
	log.Fatal(err)
}
changes := []lobsterdb.Change{
	lobsterdb.Insert("products", lobsterdb.Record{"name": "Lamp", "price": price}),
	lobsterdb.Update("products", 1, lobsterdb.Record{"price": price}),
	lobsterdb.Delete("items", 1),
}
preview, err := db.DryRun(context.Background(), changes, nil)
if err != nil {
	log.Fatal(err)
}
fmt.Println(len(preview.Records))
saved, err := db.Write(context.Background(), changes, &lobsterdb.WriteOptions{Reason: "new prices"})
if errors.Is(err, lobsterdb.ErrUnknownOutcome) {
	log.Fatal("The changes can be saved or not. Look before you send them again.")
}
if err != nil {
	log.Fatal(err)
}
fmt.Println(len(saved.InsertedIDs))
```

`DryRun` saves nothing and shows each record before and after.

After `ErrUnknownOutcome`, the changes can be saved or not. This error wraps no other one, so `errors.Is` with
`context.DeadlineExceeded` is false. A helper that repeats after a timeout then does not send a write again.

Find out with a query for something that only this write has, such as the number of an order. Send the changes again
only when it is not there.

## Files

`DownloadFile` returns the bytes and does not write to the disk. The name of the file comes from the person who saved
it, so choose the path yourself.

```go
db, err := lobsterdb.New("http://127.0.0.1:7600", os.Getenv("LOBSTER_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// This makes the collection documents, so it works one time with a database.
documents := lobsterdb.Operation("create_collection", map[string]any{
	"collection": "documents",
	"fields": []any{
		map[string]any{"name": "title", "type": "string"},
		map[string]any{"name": "scan", "type": "file"},
	},
})
scan := lobsterdb.NewFile{Name: "march.txt", Content: []byte("24.50 EUR\n")}
bill := lobsterdb.Insert("documents", lobsterdb.Record{"title": "Bill of March", "scan": scan})
saved, err := db.Write(context.Background(), []lobsterdb.Change{documents, bill}, nil)
if err != nil {
	log.Fatal(err)
}
file, err := db.DownloadFile(context.Background(),
	lobsterdb.FilePlace{Collection: "documents", ID: saved.InsertedIDs[0], Field: "scan"})
if err != nil {
	log.Fatal(err)
}
// O_EXCL does not replace a file that exists.
out, err := os.OpenFile("bill.txt", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
if err != nil {
	log.Fatal(err)
}
if _, err = out.Write(file.Content); err != nil {
	log.Fatal(err)
}
if err = out.Close(); err != nil {
	log.Fatal(err)
}
```

`UploadFile` sends the name of the file in a header and not in the address, because a proxy can write addresses to its
log. It refuses a name that could be a path, and one with characters that nobody sees.

## Errors

Each error is an `*Error`. Compare its kind with `errors.Is`:

| Kind | Meaning |
| --- | --- |
| `ErrConfig` | The address, the token or an option is not valid. Nothing was sent |
| `ErrRequest` | The client or the server refused the input. Nothing was saved |
| `ErrAuth` | The token is not valid, or its role does not permit the call |
| `ErrConnection` | There is no connection, or it broke. A write was not sent |
| `ErrTimeout` | There was no answer in time, or the context stopped the call. No write was saved |
| `ErrBusy` | The server has no place for the call now. Nothing was saved |
| `ErrServer` | The server failed. After a write, this is only a full disk, and nothing was saved |
| `ErrProtocol` | The answer is not one of a LobsterDB server, or it is too large |
| `ErrUnknownOutcome` | A write was sent, and there is no clear answer. It can be saved |

The text of an error has no value and no token. `Code` is the reason for programs, such as `not_unique`, and
`RequestID` finds the call in the log of the server. `Span` is the wrong part of a query, and `Position` is the number
of the wrong change. `ServerMessage` returns the text of the server. Do not log it: it can have names from your
request.

After a write, only an answer of the server itself with a code tells that nothing was saved. Each other answer, such
as a `503` of a proxy, is `ErrUnknownOutcome`.

`fmt` and `log/slog` show only a summary of a query, a record, a result and an error. There are two exceptions:

- `%+v` of a struct of your own prints the data when a `Query`, `Record` or `Result` is in a field whose name starts
  with a small letter. `fmt` cannot call the methods of such a field.
- JSON shows the values, because a program needs them. So a log that writes a struct of yours as JSON also writes a
  `Result` in it.

## Connection

Plain `http` works only for `127.0.0.0/8`, `[::1]` and `localhost`. Each other server needs `https`. For a private
certificate, give its authority to `WithRootCAs`. No option turns the check of a certificate off.

The client connects to `localhost` as 127.0.0.1, never ::1.

Use plain http only on the same computer, and start the server before the client. On a computer that other people use,
don't leave a client running while the server is stopped.

A `Client` is safe for many goroutines and has at most 64 connections. Make one, and call `Close` at the end. The
context of a call stops it, also while it waits for the server.

Each request has a new random value in the header `Lobster-Request-Check`, and the server sends it back. The client
refuses an answer without this value, because it can belong to another request. The error has the code
`request_check_failed`. An older server does not send the value, so the client does not work with it. The value does not
show who the server is. The certificate of `https` does that.

The client uses a connection again. With `WithReuseConnections(false)`, each request gets a new one, which is slower.

The client ignores the variables for a proxy, such as `HTTPS_PROXY`, and has no option for one.

## Limits

| Limit | Value |
| --- | --- |
| A new connection, and again its TLS handshake | 5 s, or `WithConnectTimeout` |
| A call with its repetitions | 40 s, or `WithTimeout` |
| A call with a file | 150 s, or `WithTimeout` |
| A request | 4 MiB |
| A file | 25 MiB |
| Parameters of a query, and values of a list | 1000, and 10,000 |
| Levels of lists and objects in a request | 64 |
| An answer | 17 MiB, 100,000 rows and 4,000,000 values |

The client repeats `Describe`, `Query`, `History`, `DownloadFile` and `Health` at most twice after a broken
connection or a busy server. It never repeats a write or a dry run.

## Tests

`LOBSTER_BIN` is the `lobster` program for the tests with a real server. Without it, or with a
server from before the API contract, they are skipped.

```bash
LOBSTER_BIN=/path/to/lobster go test -race .
```
