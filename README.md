<p align="center">
  <a href="https://honkdb.com/sdk/go"><img src="docs/banner.webp" width="880" alt="HonkDB for Go, with the HonkDB goose"></a>
</p>

# HonkDB for Go

<p align="center">
  <a href="https://honkdb.com/sdk/go"><b>Website</b></a> ·
  <a href="docs/guide.md"><b>Guide</b></a> ·
  <a href="https://honkdb.com/docs/honkquery"><b>Query language</b></a> ·
  <a href="https://github.com/Alexander-Tyagunov/HonkDB"><b>HonkDB</b></a> ·
  <a href="CHANGELOG.md"><b>Changes</b></a> ·
  <a href="SECURITY.md"><b>Security</b></a>
</p>

<p align="center">
  <a href="https://pkg.go.dev/github.com/Alexander-Tyagunov/honkdb-go"><img src="https://img.shields.io/github/v/tag/Alexander-Tyagunov/honkdb-go?label=pkg.go.dev&color=2f8f5b" alt="The version on pkg.go.dev"></a>
  <a href="#compatibility"><img src="https://img.shields.io/badge/state-before%201.0-d98a1f" alt="State: before version 1.0"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-Apache%202.0-3f70f2" alt="Licence: Apache 2.0"></a>
  <a href="#compatibility"><img src="https://img.shields.io/badge/Go-1.26.12%2C%201.27.5%20or%20later-9c6b43" alt="Go 1.26.12 or a later 1.26, or 1.27.5 or later"></a>
  <a href="#install"><img src="https://img.shields.io/badge/other%20modules-none-262b42" alt="other modules: none"></a>
</p>

The client connects a Go program to a [HonkDB](https://honkdb.com) server. It uses only the standard library, and many
goroutines can share one client.

## Install

Run this in the folder of your module:

```bash
go get github.com/Alexander-Tyagunov/honkdb-go@v0.1.0
```

The module is on [pkg.go.dev](https://pkg.go.dev/github.com/Alexander-Tyagunov/honkdb-go). To use the source code instead,
get it beside your module. Then run the other two commands in the folder of your module:

```bash
git clone https://github.com/Alexander-Tyagunov/honkdb-go.git
```

```bash
go mod edit -replace github.com/Alexander-Tyagunov/honkdb-go=../honkdb-go
```

```bash
go get github.com/Alexander-Tyagunov/honkdb-go
```

## Start a server

The examples work with the demo shop. Make it with the program `honk` from
[honkdb.com/download](https://honkdb.com/download):

```bash
honk demo shop.honk
```

Make a token that can only read, and put it into the variable `HONK_TOKEN` of this terminal. It is not on the screen and
not in the history of the shell:

```bash
HONK_TOKEN="$(honk user add shop.honk my-app --role read)" && export HONK_TOKEN
```

Start the server in a second terminal:

```bash
honk serve shop.honk
```

## Query

This prints the name and the price of each product that costs more than 5.00:

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
least, err := honkdb.ParseDecimal("5.00")
if err != nil {
	log.Fatal(err)
}
result, err := db.Query(context.Background(), honkdb.Query{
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

The import is `honkdb "github.com/Alexander-Tyagunov/honkdb-go"`. A `Decimal` keeps each digit of an amount.

## Change a record

`Edit` reads the fields that you name, gives them to your function and saves what it returns. When another program
changed one of these fields in the meantime, the client reads them again and runs the function again, so no change gets
lost. This needs a token with the role `write`. **This example changes item 2** of the demo shop.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this changes item 2. Try it with the demo shop.
addOne := func(_ context.Context, item *honkdb.RecordView) (honkdb.Record, error) {
	quantity, err := item.Int("quantity")
	if err != nil {
		return nil, err
	}
	return honkdb.Record{"quantity": quantity + 1}, nil
}
_, err = db.Edit(context.Background(), "items", 2, []string{"quantity"}, addOne, nil)
if errors.Is(err, honkdb.ErrUnknownOutcome) {
	log.Fatal("The change can be saved or not. Look before you make it again.")
}
if err != nil {
	log.Fatal(err)
}
```

**The function can run up to 5 times.** So it must not send a mail, charge money or do anything else outside the
database. The [guide](docs/guide.md#change-a-record) has the rules.

### When the answer is lost

When a connection breaks after a write was sent, the error is `ErrUnknownOutcome`: the changes can be saved or not. With
the option `WithWriteKeys(true)`, the client can send the write again, and the server saves it only one time. **HonkDB
0.1.0 cannot open the database after the first such write.** Read the [details](docs/guide.md#repeat-a-write-safely)
before you use it.

## What the client can do

| Task | In Go | Guide |
| --- | --- | --- |
| Ask a query, with values apart from the text | `Query` | [Query](docs/guide.md#query) |
| Change a record without a lost change | `Edit` | [Change a record](docs/guide.md#change-a-record) |
| Insert, update and delete in one transaction, or try it first | `Write`, `DryRun` | [Write](docs/guide.md#write) |
| Get all rows of a large query | `Export` | [Export](docs/guide.md#export) |
| Load many records in one transaction | `Load`, `DryRunLoad` | [Load](docs/guide.md#load) |
| Save and read files | `UploadFile`, `DownloadFile` | [Files](docs/guide.md#files) |
| Add fields to a collection | `AddFields` | [New fields](docs/guide.md#add-a-field) |
| Rename a field or a collection | `RenameField`, `RenameCollection` | [New names](docs/guide.md#rename-a-field-or-a-collection) |
| Look at the collections and fields | `Schema`, `Describe` | [Schema](docs/guide.md#schema) |
| Try a regular expression on your data | `TryPattern` | [Patterns](docs/guide.md#try-a-pattern) |
| Keep notes for agents and people | `Remember`, `Recall`, `Forget` | [Memory](docs/guide.md#memory) |
| Read and publish the content of a website | `Content`, `Write` | [Website content](docs/guide.md#content-of-a-website) |

The server marks some of these parts as drafts, so their form can still change: new fields, renames, loads, exports,
patterns, memory and website content. [COMPATIBILITY.md](COMPATIBILITY.md) says what an older server does with them.

## Keep the token and the data safe

- Put each value into `Params`, and never into the text of the query.
- For another computer, the address needs `https`. The client always checks the certificate, and no option turns this
  off.
- Use plain http only on the same computer, and start the server before the client. On a computer that other people use,
  don't leave a client running while the server is stopped.
- Give the client a token with the smallest role that is sufficient, and never write the token into code.
- A connection that you saved in the app of HonkDB or with `honk connection` is only for the programs of HonkDB. Make a
  token of its own for your program, so that you can remove one without the other.
- After a lost answer to a write, the change can be saved or not. Look for `ErrUnknownOutcome`, and look at
  the data before you send it again.

[SECURITY.md](SECURITY.md) says how to report a problem.

## Compatibility

The client needs Go 1.26.12 or a later 1.26, or Go 1.27.5 or later. Earlier versions have known vulnerabilities in
packages that the client uses.
[COMPATIBILITY.md](COMPATIBILITY.md) has the versions in the tests, and what is not tested.

The client needs HonkDB 0.2.0 or later. It checks the header `Honk-Request-Check` of each answer, and refuses a server
that does not send it back. The names in the client can change before its version 1.0.

## Documents

- [Guide](docs/guide.md): each call with its rules, limits and errors. A test compares its examples with programs that
  the tests build.
- [honkdb.com/sdk/go](https://honkdb.com/sdk/go): the short page, with the command to install a release.
- [The server](https://honkdb.com/docs/server) and [People and apps](https://honkdb.com/docs/users): tokens, roles and TLS.
- [HonkQuery](https://honkdb.com/docs/honkquery): the query language.
- [HTTP API](https://honkdb.com/docs/api): what the client sends.
- The other SDKs: [Python](https://github.com/Alexander-Tyagunov/honkdb-python), [JavaScript and TypeScript](https://github.com/Alexander-Tyagunov/honkdb-js), [Java](https://github.com/Alexander-Tyagunov/honkdb-java), [Rust](https://github.com/Alexander-Tyagunov/honkdb-rust).

## Tests

This needs the program `honk`, which `cargo build --release -p honk-cli` makes in the repository of HonkDB. It runs all
checks and downloads nothing:

```bash
scripts/check.sh /path/to/go ../HonkDB/target/release/honk
```

## Licence

[Apache 2.0](LICENSE)
