# LobsterDB for Go

A client for a [LobsterDB](https://github.com/Alexander-Tyagunov/LobsterDB) server.
It uses only the standard library, and needs Go 1.26.12 or a later 1.26, or Go 1.27.5 or later.

There is no release yet, and the names can change until then.

## Change a record

`Edit` reads the fields that you name, calls your function with them, and saves the result. When another client changed
one of these fields in the meantime, `Edit` reads again and calls the function again. So no change is lost.

```go
db, err := lobsterdb.New("http://127.0.0.1:7600", os.Getenv("LOBSTER_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this changes item 2. Try it with the demo shop.
addOne := func(_ context.Context, item *lobsterdb.RecordView) (lobsterdb.Record, error) {
	quantity, err := item.Int("quantity")
	if err != nil {
		return nil, err
	}
	return lobsterdb.Record{"quantity": quantity + 1}, nil
}
_, err = db.Edit(context.Background(), "items", 2, []string{"quantity"}, addOne, nil)
if errors.Is(err, lobsterdb.ErrUnknownOutcome) {
	log.Fatal("The change can be saved or not. Look before you make it again.")
}
if err != nil {
	log.Fatal(err)
}
```

The function can run up to 5 times. It must only calculate, and not send mail, charge money or do anything else outside
the database. The [guide](docs/guide.md#change-a-record) has the details, and the start of a server for this example.

## When the answer is lost

When a connection breaks after a write was sent, the error is `ErrUnknownOutcome`: the changes can be saved or not. With
the option `WithWriteKeys(true)`, the client can send the write again, and the server saves it only one time. **LobsterDB
0.1.0 cannot open the database after the first such write.** Read the
[details](docs/guide.md#repeat-a-write-safely) before you use it.

## More

- [Add a field](docs/guide.md#add-a-field) to a collection that has records, with a dry run first.
- [Memory](docs/guide.md#memory): short notes that agents and people save for each other.
- [Try a pattern](docs/guide.md#try-a-pattern) on texts and on a field.
- [Schema](docs/guide.md#schema): the collections, fields and rules as values for a program.
- [Export](docs/guide.md#export) all rows of a query, and [load](docs/guide.md#load) many changes in one transaction.
- [Replace only the file that you read](docs/guide.md#replace-only-the-file-that-you-read).
- [Guide](docs/guide.md): queries, values, changes, writes, files, errors, connections and limits, with examples that a
  test runs.
- [COMPATIBILITY.md](COMPATIBILITY.md): the versions in the tests, and what is not tested.
- [SECURITY.md](SECURITY.md): how to report a problem.
- [CHANGELOG.md](CHANGELOG.md): what changed.

This runs all checks and downloads nothing:

```bash
scripts/check.sh /path/to/go /path/to/lobster
```
