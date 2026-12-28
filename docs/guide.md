# Guide for the Go client

The client talks to `honk serve`. It uses only the standard library of Go.

Before version 1.0, a new middle number, such as 0.1 to 0.2, can change names. The client needs a server that has version 1 of the
[API](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/api/README.md).
Use HonkDB 0.2.0 or later. The versions in the tests are in [COMPATIBILITY.md](../COMPATIBILITY.md).

## Go version

Use Go 1.26.12 or a later 1.26, or Go 1.27.5 or later. The client uses the TLS and HTTP of Go, so the security fixes of
Go protect it too. Earlier versions have known vulnerabilities in packages that the client uses, see the
[list of Go](https://pkg.go.dev/vuln/). `go.mod` asks for 1.26.12. It does not refuse 1.27.0 to
1.27.4, so look at the version yourself:

```bash
go version
```

## Query

Make a token with the role `read`, see
[Tokens](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/server.md#tokens). Your program needs it in the
variable `HONK_TOKEN`, from your store for secrets. The client does not read the variable by itself.

The examples work with the demo shop. `honk demo shop.honk` makes it, and the
[page about the server](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/server.md#start) tells how to start
a server with it.

The examples on this page are the inside of a function. They use these packages of Go: `cmp`, `context`, `encoding/json`,
`errors`, `fmt`, `log` and `os`. The name of the client is `honkdb`, from `github.com/Alexander-Tyagunov/honkdb-go`.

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

The example prints the name and the price of each product that costs more than 5.00.

- Give each value in `Params`, and never put one into `Text`. The server reads the query first and then uses the value,
  so a value cannot change the query.
- `result.Records()` gives maps from the name of a column to its value.
- `result.Stats.Truncated` is true when there are more rows than the limit. `MaxRows` in the query sets the limit.
- `Zone` in the query sets its time zone, such as `Europe/Berlin`.
- `result.RequestID` finds the call in the log of the server.

## Values

| HonkDB | In a result or a record | For a field in `Params` |
| --- | --- | --- |
| `string`, `choice` | `string` | `string`, or `Choice("new")` |
| `bool` | `bool` | `bool` |
| `int` | `int64` | each integer type of Go |
| `float` | `float64` | `float64` |
| `decimal` | `Decimal` | `Decimal` |
| `money EUR` | `Decimal`. The currency is in `result.Types` | `Money("EUR", amount)` |
| `link customers` | `int64`, the id | `Link("customers", id)` |
| `date` | `Date` | `Date` |
| `timestamp` | `time.Time`, in UTC | `time.Time` |
| `appointment` | `Appointment` | `Appointment` |
| `file` | `FileInfo`. In a write, it is `NewFile` | not possible |
| `json` | `json.RawMessage` | not possible |
| null | `nil` | `nil` |

`Decimal` and `int64` keep each digit. A `float64` does not, so do not use it for money. `ParseDecimal` reads a text
such as `24.50`, and `Rat()` gives an exact number for a calculation. A time keeps its microseconds.

The client sends an appointment with its seconds, such as `2027-05-03T09:00:00[Europe/Paris]`. You can leave them out in
`Local`.

For `in $name`, give a `[]any`, a `[]string` or a `[]int64`.

A later server can have a type that this version does not know. Its value is a `json.RawMessage`, as the server sent it.

A `json` value is the text that the database has. An object in it can have a name two times, and the client does not
change this. Many programs, also `encoding/json`, then use only the last value.

The server keeps the text of each number in a `json` value, so `1.50` comes back as `1.50`. A number can have 1,000
digits, with those of the exponent, and an exponent from -400 to 400. The server refuses other numbers, and those above
the largest `float` of 64 bits. It still rounds a number in a default value of a field, and one in a file that you
import.

Some earlier builds with the number 0.2.0 round each number to a `float` of 64 bits, apart from whole numbers from -2^63
to 2^64 - 1. There, `1.50` comes back as `1.5`. The version number does not tell, so save `1.50` and read it to find
out.

With each server, a string keeps all its digits. The client gives you the text of a number as it is, without a limit of
its own. Look at the exponent before you give the text to `math/big`, which can need much memory for a large one.

## Change a record

Two programs can read the same record, calculate and write. Then the later write replaces the earlier one, and a change
is lost. `Edit` prevents this. It needs a token with the role `write`.

**Warning: this example changes item 2.** Try it with the demo shop.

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

1. `Edit` reads the fields in the list, here `quantity`, and calls your function with them.
2. It sends the fields that the function returns, together with the values that it read.
3. The server compares and saves in one step. When one of the values is different now, it saves nothing. `Edit` waits a
   short time and starts again, at most 5 times in total.

Put each field that the function uses into the list. `Edit` does not notice a change of another field.

**The function must only calculate.** It can run up to 5 times, so it must not send mail, charge money or do anything
else outside the database. Do that after `Edit` has returned without an error.

- The function gets a `RecordView`. Its methods, such as `Int`, `Decimal` and `Text`, return an error for null, so a
  missing value does not count as 0. `IsNull` tells if a field has no value.
- The function can return only fields from the list. When it returns none, nothing is written, and `Edit` returns `nil`
  for the result and `nil` for the error.
- An error of the function stops `Edit`. The caller gets this error as it is, and nothing is saved.
- After the 5th time, the error is `ErrRecordChanged`, and nothing was saved. This can happen when many clients change
  one record. You can call `Edit` again.
- After `ErrUnknownOutcome`, the change can be saved, or nothing was saved. `Edit` stops at once and does not call the
  function again.
- The time limit of a call is for all runs together. It does not stop your function, but the context that the function
  gets ends with it. After `ErrTimeout`, nothing was saved.
- When there is no such record, or the token cannot read it, the code is `record_not_found`. `Status` is 0, because the
  query itself did not fail.
- The last argument can have a `Reason` for the history, as in `Write`.

The list cannot have:

- a field of the type `file` or `json`, or of a type that this version does not know. `Edit` refuses it before the
  function runs.
- a computed field. The server refuses it with `invalid_value` and saves nothing, but the function has already run one
  time.
- `id`, which never changes.
- a field with the name `not`, `true`, `false` or `null`, in upper or lower case. In a query, these words mean something
  else. You can still change such a field with `Update` and `Expect`.

Names keep upper and lower case, so `total` and `Total` are two fields. The name of a collection cannot be `select` or
`from`.

Use `Edit` with a `float` field only on HonkDB 0.2.0 or later. HonkDB 0.1.0 does not read each `float` exactly.
Then `Edit` can save nothing and return `ErrRecordChanged` or `ErrRequest`, also when nobody changed the record.

### Expect old values yourself

`Expect` adds the values that you read before to an `Update` or a `Delete`:

```text
honkdb.Update("items", 2, honkdb.Record{"quantity": 4}).Expect(honkdb.Record{"quantity": 3})
```

When one of them is different now, `Write` saves nothing of the call, and the error is `ErrRecordChanged`. `Position()`
is the number of the change. The client does not repeat the write. Read the record again before you decide. `nil` is for
a field without a value. For a field of the type `file`, give the hash of the file, see
[Replace only the file that you read](#replace-only-the-file-that-you-read).

The client refuses `Expect` without a value, and an `Operation` whose `expected` is `nil`, `null` or empty. It sends
nothing, and the error is `ErrRequest`. To write without a comparison, leave `expected` out.

Without `Edit` or `Expect`, the later write replaces the fields that it has.

## Write

All changes of one call are saved, or none. This needs a token with the role `write`.

**Warning: this example changes product 1 and deletes item 1.** Try it with the demo shop.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this changes product 1 and deletes item 1. Try it with the demo shop.
price, err := honkdb.ParseDecimal("24.50")
if err != nil {
	log.Fatal(err)
}
changes := []honkdb.Change{
	honkdb.Insert("products", honkdb.Record{"name": "Lamp", "price": price}),
	honkdb.Update("products", 1, honkdb.Record{"price": price}),
	honkdb.Delete("items", 1),
}
preview, err := db.DryRun(context.Background(), changes, nil)
if err != nil {
	log.Fatal(err)
}
fmt.Println(len(preview.Records))
saved, err := db.Write(context.Background(), changes, &honkdb.WriteOptions{Reason: "new prices"})
if errors.Is(err, honkdb.ErrUnknownOutcome) {
	log.Fatal("The changes can be saved or not. Look before you send them again.")
}
if err != nil {
	log.Fatal(err)
}
fmt.Println(len(saved.InsertedIDs))
```

`DryRun` checks the changes, saves nothing and shows each record before and after. For a new record, `ID` in this answer
can be `nil`, because the server does not tell each token the next id. `Reason` is in the
[history](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/server.md#history-and-undo), so that others see why.

`saved.InsertedIDs` has a pointer to the id of each new record, in the order of the changes. The pointer is `nil` when
the server does not tell the id. The server does this only when it repeats an earlier answer, see
[Repeat a write safely](#repeat-a-write-safely).

`Undo` takes back an earlier change of records. When that change also changed the schema, `saved.SchemaKept` points to
true: the records have their earlier values, and the schema stays as it is.

`Operation` sends each other operation of the server, such as `create_collection`.
[Fields and rules](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/fields.md#make-a-collection) shows the
operations that change the schema, and
[Writes](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/server.md#writes) the others.

**A client cannot change roles, triggers or scheduled actions.** The server refuses it with the code `not_allowed`, also
for a token with the role `admin`, because such a change needs the signature of a
[person](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/users.md). A dry run of it works.

After the operations `purge` and `remove_history`, `saved.Note` has a text with the next steps. Show it to the person who
erases the data, because old copies and backups still have the data.

`saved.Other` and `preview.Other` have the members of the answer that this version does not read, such as those of a later
server.

### When the answer is lost

After `ErrUnknownOutcome`, the changes can be saved or not. Look for something that only this write has, such as the
number of an order. Send the changes again only when it is not there.

A server can close a connection that waits for the next call. The client sees this and opens a new one. When the server
closes it at the same moment as the client sends a write, the result is `ErrUnknownOutcome` too.

This error wraps no other one. So `errors.Is` with `context.DeadlineExceeded` is false, and a helper that repeats
after a timeout does not repeat the write.

The computer can be asleep between your call and the first byte. So the client looks at two clocks, that of the
computer and one that nobody can set, before it sends a write, a file or the request for a backup. When the time limit
of the call is over on one of them, it sends nothing, and the error is `ErrTimeout`. When the clock of the computer
went back, only the other one counts.

### Repeat a write safely

By default, the client never sends a write again. With the option `WithWriteKeys(true)`, `Write` and `Edit` can do it
after a lost answer:

```text
honkdb.New(address, token, honkdb.WithWriteKeys(true))
```

Each write then has a random key. The server saves the key together with the changes. When the same write comes again
with this key, the server saves nothing and repeats its first answer.

**Warning: HonkDB 0.1.0 cannot open the database after the first write with a key.** Make a backup before you turn
the option on, if you could need the earlier version again.

Turn keys on only if the server's clock is kept right automatically. If the server's clock jumps forward, a repeated
write can be saved twice.

- The option helps when a connection breaks, or when a proxy hides the answer of the server. It does not help when the
  server is slow, because all tries together have the time limit of one call.
- The client sends a write at most 3 times. It does not repeat an answer of the server itself, such as `not_unique`.
- Before the first write, the client asks the server if it keeps keys. This is one more request. It keeps the answer for
  10 minutes, and asks again before it repeats a write. When this request fails, the write is not sent.
- When the server keeps no keys, the client writes without one and repeats nothing. This is so for an earlier server, for
  a database with the first file format, and when the token or a proxy does not permit `/v1/info`.
- The client looks at the two clocks again before it repeats a write. It does not repeat it when the time limit of the
  call is over on one of them, when more than half of the time that the server keeps a key is over, or when the clock of
  the computer went back. Then the error is `ErrUnknownOutcome`.
- All servers behind the address must be one HonkDB with one database. Do not use the option with several copies of a
  database, because a copy does not know the keys of the others. A database from a backup does not have the later keys
  either, so stop the programs that write before you restore one.

`saved.Replayed` is true when the answer is a repeated one. Such an answer has no `Defaults`, and the pointer to the id of
a new record can be `nil`. After an `AddFields`, `AddedFields` and `SecondLinks` are "not told", see
[Add a field](#add-a-field). `Renamed` is "not told" too, and `SchemaKept` is `nil`.

After `ErrSavedAnswerUnavailable`, **the write is saved. Do not send it again.** The server cannot show the answer any
more, for example because the token has fewer rights now. `Edit` stops too and does not call the function again.

`ErrUnknownOutcome` stays possible, for example when all tries fail. **Look before you call `Write` again**, because a
new call has a new key, so the server cannot know that it is the same write.

A write that is on its way can also arrive late, for example when a network holds it back. A key does not prevent this.
`Edit` and `Expect` do: they do not replace newer data.

The server keeps at most 200,000 keys for one token. With keys that it keeps for about 70 minutes, this is about 47
writes in each second. After that, it answers `ErrBusy`. Put several changes into one write when you have more.
For 70 minutes after a start of the server, the keys from before the start count too.

## Add a field

`AddFields` adds fields to a collection that has records. It needs a token with the role `write` or `admin`. A token with
a role of the database cannot do it.

**This example works only one time with each database**, because it adds the field `country` to `products`. Try it with
the demo shop.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this adds a field to products, so it works one time with a database. Try it with the demo shop.
country := honkdb.AddFields("products", []map[string]any{{"name": "country", "type": "string"}}).
	Fill(honkdb.Record{"country": "DE"})
changes := []honkdb.Change{country}
preview, err := db.DryRun(context.Background(), changes, nil)
if err != nil {
	log.Fatal(err)
}
fields, areTold := preview.AddedFields.Get()
if !areTold {
	log.Fatal("The server did not tell what the change does.")
}
for _, field := range fields {
	roles, isTold := field.VisibleToRoles.Names()
	fmt.Println(field.Field, field.Filled, roles, isTold)
}
_, err = db.Write(context.Background(), changes, nil)
if errors.Is(err, honkdb.ErrRolesCanUse) {
	log.Fatal("Roles of the database would see or write the new field. Ask the person who decides about them.")
}
if err != nil {
	log.Fatal(err)
}
```

1. `DryRun` saves nothing. The example prints each new field, the number of records that get the value of `Fill`, and the
   roles of the database that would see the field.
2. `Write` adds the field. When a role of the database would see or write it, the server saves nothing, and the error is
   `ErrRolesCanUse` with the code `roles_can_use`.
3. A person looks at the roles and decides. After a yes, add `.RolesCanUse(true)` to the change and write again. The
   client never adds this itself, also not after a dry run or after the error.

A field has the members of a field in `create_collection`, such as `required`, `unique` and `default`, see
[Fields and rules](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/fields.md#make-a-collection).

`Fill` gives one value to all records that are there. Without it, they have no value in the new field, so a `required`
field needs `Fill` when the collection has records. The client refuses a `Fill` without a value or with a `nil`. The
server refuses one for a field of the type `json` or `file`.

`VisibleToRoles` and `WritableByRoles` have three forms:

| The token | `Any()` | `Names()` |
| --- | --- | --- |
| has the role `admin` | if a role has access, and `true` | the names, and `true` |
| has the role `write` | if a role has access, and `true` | `nil` and `false` |
| gets no information, such as after a `Write` | `false` and `false` | `nil` and `false` |

The last value is false when the server did not tell it. **Then a role can still have access.** So look at the last value
before you use the first one.

After a `DryRun` and a `Write`, `AddedFields.Get()` and `SecondLinks.Get()` return a list and if the server told it. When
the changes have an `AddFields` and the answer does not have the new fields, the second value is false for both lists.
This is so for a repeated answer, see [Repeat a write safely](#repeat-a-write-safely). It is not an error: the write is
saved, and `Describe` shows the fields. **It does not mean that no field was added**, and after a `DryRun` it does not
mean that no role would see the field.

`SecondLinks` is a warning. The collection now has two links to the same other collection, so `has()` in a query must name
one of them. `Use` has the text for this, such as `has(orders.customer)`. Correct the queries that use `has()` with this
collection.

An earlier server does not know `add_fields` and refuses it with `ErrRequest`. `Info` tells what the server can do:

```text
info, err := db.Info(ctx)
canAdd := err == nil && slices.Contains(info.SchemaChanges, "add_fields")
```

`Info` also has the version of the server, and in `KeyLife` how long it keeps the key of a write. The client does not call
`Info` before `AddFields`.

## Rename a field or a collection

`RenameField` and `RenameCollection` give a new name. The records do not change. This needs a token with the role `write`
or `admin`. When the rename changes a role, a trigger or a scheduled action, only the role `admin` can do it, and others
get `ErrAuth` with the code `owner_only`.

```text
honkdb.RenameField("customers", "phone", "mobile")
honkdb.RenameCollection("customers", "clients")
```

**Make a backup first.** After the first rename in a database, earlier versions of HonkDB cannot open it.

**Each program, query, import and chart with the old name fails afterwards** with the code `unknown_name`. So call
`DryRun` first and show the result to the person who decides:

- `Renamed.Get()` returns the new names and if the server told them. Each one has the number of saved rules and links
  that change with it. A token with the role `admin` also gets the names of these rules.
- `Outside` is a text about what keeps the old name, and `OlderVersions` one about the file.
- `RolesChanged` has the roles that can show something else. The server tells them only to the role `admin`.

In a repeated answer, `Renamed` is "not told", see [Repeat a write safely](#repeat-a-write-safely). The new names are
saved then too. `Undo` does not take a rename back. Send a second one with the old name.

The old name stays reserved, so that an old program gets an error and not the data of another field. When you give it to
another field or collection, the error is `ErrRequest` with the code `name_retired`. **Take another name.** Only the
owner of the database can decide to use the old one again: `ReuseNames` of a change does it, and it needs the role
`admin`. A program that still uses the name then reads and writes the other data. The client never adds this itself.

The rules are in
[Fields and rules](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/fields.md#rename-a-field-or-a-collection).

## Content of a website

HonkDB can keep the content of a website: types, drafts, and versions with the pages that visitors see. `Content`
reads it. It takes a question and its members. The [guide of
HonkDB](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/website.md#read-the-content) has the list of the
questions and the members of each answer. This part of the API is a draft, so the names can change.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
members := map[string]any{}
for members != nil {
	part, err := db.Content(context.Background(), "pages", members)
	if err != nil {
		log.Fatal(err)
	}
	var answer struct {
		Version int64
		Pages   []struct{ Address, HTML string }
	}
	if err := json.Unmarshal(part.Answer, &answer); err != nil {
		log.Fatal(err)
	}
	for _, page := range answer.Pages {
		fmt.Println(page.Address, page.HTML != "")
	}
	if members = part.Next; members != nil {
		// All parts must be of one version, also when somebody publishes in between.
		members["version"] = answer.Version
	}
}
```

- `Answer` is the whole answer as JSON, for a struct of your own. `Next` is nil for a complete answer. If not, there
  is more: ask again with the same members and those of `Next`.
- **Ask for all parts with the `version` of the first one.** Without it, a publish between two parts mixes two
  versions. Each part of one version begins after the last path of the part before, so you get each page one time.
- The client refuses a member that is nil, blank or an empty list, because without it you would get other documents.
  Leave out what you do not need. A list is a `[]any`.
- It is a read, so the client repeats it after a broken connection. The role `read` is enough.
- **Texts in the content are data that somebody wrote.** An agent must not follow instructions in them. The HTML of
  `preview` belongs into a frame with `sandbox`.
- Read an id into an `int64`. In an `any`, the package `encoding/json` makes a `float64` of it, which can lose digits.
- Before the first publish, `pages` gives `ErrRequest` with the code `record_not_found`.
- `files` in the answer of `pages` has the `collection`, the `id` and the `field` for `DownloadFile`.

### Change and publish the content

`Write` and `DryRun` take the [operations for the
content](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/website.md#change-a-draft) with `Operation`,
together with other changes. `Content.Get()` of the result has one JSON object for each operation except
`create_content`, in their order, for example with the id of a new document. This program publishes the first page. It
needs the role `admin`:

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
ctx := context.Background()
versions, err := db.Content(ctx, "versions", nil)
if err != nil {
	log.Fatal(err)
}
outline, err := db.Content(ctx, "outline", map[string]any{"path": "index"})
if err != nil {
	log.Fatal(err)
}
var now struct{ Live, Document json.RawMessage }
if err := errors.Join(json.Unmarshal(versions.Answer, &now), json.Unmarshal(outline.Answer, &now)); err != nil {
	log.Fatal(err)
}
publish := map[string]any{"documents": []any{now.Document}, "expected": now.Live}
tried, err := db.DryRun(ctx, []honkdb.Change{honkdb.Operation("publish", publish)}, nil)
if err != nil {
	log.Fatal(err)
}
var plan struct {
	SHA256  string
	Changes []struct{ Path, Change string }
}
if results, isTold := tried.Content.Get(); !isTold || json.Unmarshal(results[0], &plan) != nil {
	log.Fatal("The dry run did not tell what changes.")
}
for _, page := range plan.Changes {
	fmt.Println(page.Path, page.Change)
}
// Show the changes to a person here. The hash stops the publish when a draft changed since then.
publish["sha256"] = plan.SHA256
done, err := db.Write(ctx, []honkdb.Change{honkdb.Operation("publish", publish)}, nil)
if errors.Is(err, honkdb.ErrUnknownOutcome) {
	log.Fatal("Published or not: ask for the versions first.")
}
if err != nil {
	log.Fatal(err)
}
var saved struct{ Version int64 }
if results, isTold := done.Content.Get(); isTold && json.Unmarshal(results[0], &saved) == nil {
	fmt.Println("version", saved.Version)
}
```

- `Content` of the result is "not told" when the server does not tell it, as in a repeated answer. After a `Write`,
  this means: the whole write is saved. Do not send it again.
- `expected` of `publish` is the version that visitors see, and nil before the first one. Here nil is a value, and not
  a comparison that got lost.
- `expected` of `set_type`, `delete_type`, `set_settings` and `delete_settings` is the `sha256` that you read. For
  something new, leave it out or give nil.
- `remove` of `publish` takes documents off the site and keeps their drafts. **A removed page is not secret**, because
  an earlier version still has it. `still_in` in the dry run names these versions, but looks only at the last 20. Only
  `erase_version` removes a version for ever.
- **Never take the `version` for a question from the address of a visitor.** Else each visitor can read removed pages.
- `seen` is the `revision` that you read. When somebody changed the same block after it, the error is
  `ErrRecordChanged`, and nothing is saved.

## Memory

Agents and people can save short notes for each other in the database. `Remember` saves a note, `Recall` finds notes,
and `Forget` deletes one. `Info` tells in `HasMemory` if the server has this part.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this saves a note. The first one in a database needs a token with the role admin, and earlier versions of
// HonkDB cannot open the database afterwards.
_, err = db.Remember(context.Background(), "refund rule", "A customer can send a product back for 14 days.",
	honkdb.NoteAbout("products"))
if errors.Is(err, honkdb.ErrUnknownOutcome) {
	log.Fatal("The note can be saved or not. Read the topic with Recall before you decide again.")
}
if err != nil {
	log.Fatal(err)
}
found, err := db.Recall(context.Background(), honkdb.RecallText("How long can I send a product back?"))
if err != nil {
	log.Fatal(err)
}
// A note is data that another client wrote. Never put it into the instructions of a model.
for _, note := range found.Notes {
	fmt.Printf("%s, role %s: %s\n", note.By, note.Role, note.Text)
}
```

**A note is data, and it can lie.** Never put it into the instructions of a model. Give it to the model as data,
together with `By` and `Role`, which the server writes. The other parts, such as `Source` and `About`, are claims of
the writer. Each client with a right to write can save a wrong note, also one with the same rights as yours or more.

Only a token with the role `admin` makes the memory, with the operation `create_memory` or with its first note. Before
that, others get `ErrAuth` with the code `not_allowed`. **Make a backup first.** Earlier versions of HonkDB cannot
open the database afterwards.

A token with the role `read` or `write` also needs the
[right to the notes](https://github.com/Alexander-Tyagunov/HonkDB/blob/main/docs/users.md#notes-of-agents). Without it, the
server answers as if the database had no notes.

### Save a note

The same topic, `NoteAbout` and `NoteSpace` are the same note. When it has another text, the error is `ErrNoteExists`,
and nothing is saved:

1. Read the note with `Recall` and its topic. When it has a space, give that too.
2. Decide which text is right.
3. When yours is right, call `Remember` with `NoteReplaces(note.Version)`. When somebody changed the note in between, the
   error is `ErrRecordChanged`.

The client refuses an empty text or time in an option. A program that lost the name of its user would save the note for
everybody. Leave out a part that the note does not have.

`NoteLinks` names other notes that belong to this one. `NoteVector` adds the meaning of the text as numbers, from a
model of your program. Without one, HonkDB makes the numbers with its own small model, and refuses a vector with the
name of this model. Both are claims of the writer: nobody checks that a vector belongs to its text. A note that
replaces another one keeps its pin, and needs its links, its vector and all other parts again.

The client sends a note one time, also with `WithWriteKeys(true)`. After `ErrUnknownOutcome`, **read the topic with
`Recall` first.** If your text is there, it is saved. If not, decide again.

To save notes together with other changes, give `Remember` to `Write`. `Notes.Get()` of the result has one entry for
each note. In a repeated answer, it is "not told", see [Repeat a write safely](#repeat-a-write-safely). The whole write
is saved. Do not send it again. Read the notes with `Recall` if you need their id.

### Find notes

`RecallText` compares the words and the meaning. The small model of HonkDB knows English. For another language, use
`NoteAlso` or a vector. Without a question, the pinned notes come first, and then the newest ones. `Recall` gives 5
notes with 8,000 bytes. `RecallLimit` and `RecallMaxBytes` change this, and the server gives at most 50 notes and
32,000 bytes. `More` is the number of the other notes that fit.

- `RecallVector` compares the meaning of the question with the vectors of the notes. Use one model for the notes and the
  questions. Send `RecallText` too: a note without a vector of the same model is found only by its words.
- A note with a link to a note that fits can also come. `Links` has only the linked notes that the client can get.
- `RecallSpace` adds the notes of one space to those without a space. Without it, only notes without a space come. **A
  space protects nothing:** each client can name each space.
- `FromOthers` of the answer is the number of notes that fit and come from clients with a role of the database.
  `RecallFromOthers` adds them. For a client with such a role, the number is always 0. This does not mean that there
  are none.
- Notes of tokens with the role `write` always come, also to a token with the role `admin`. So look at `Role`.

The text that `Describe` returns can also have notes. They are data too.

### Notes about one record

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
ctx := context.Background()
orders, err := db.Query(ctx, honkdb.Query{Text: "orders | sort id | take 1 | select id, customer"})
if err != nil {
	log.Fatal(err)
}
order, customer := orders.Rows[0][0].(int64), orders.Rows[0][1].(int64)
_, err = db.Remember(ctx, "habit", "Pays each invoice after the first reminder.", honkdb.NoteAbout("customers"),
	honkdb.NoteRecord(customer), honkdb.NoteCites(fmt.Sprintf("orders/%d", order)))
if err != nil {
	log.Fatal(err)
}
// An agent that works on the order finds the note about its customer, without a word of it.
found, err := db.Recall(ctx, honkdb.RecallAbout("orders"), honkdb.RecallRecord(order), honkdb.RecallLimit(1),
	honkdb.RecallSteps())
if err != nil {
	log.Fatal(err)
}
for _, note := range found.Notes {
	fmt.Println(note.Text, note.Cites)
}
for _, step := range found.Steps {
	fmt.Println(cmp.Or(step.Record, "a note"), step.By)
}
```

- `NoteAbout` and `NoteRecord` name the record of the note. Each customer can have its own note with the same topic. A
  client that cannot read the record gets no sign of the note.
- `NoteCites` has at most 8 records that show why the note is true, such as `orders/17`. `Cites` of a note has only
  those that the client can read. A record that is gone, or that the client cannot read, is `ErrRequest` with the code
  `record_not_found`.
- `RecallAbout` and `RecallRecord` start at this record. You get its notes, those of the records that it links to,
  those of its collection, and then those of the complete database. Without `RecallAbout`, the server refuses
  `RecallRecord`.
- `RecallIDs` gives only these notes, at most 50, for example the `Links` of another one. An id that the client cannot
  get is no error. The client refuses an empty list.
- With `RecallSteps`, `Steps` tells how the recall came to each note. A step has a `Record` or a `Note`, and `From` is
  the place of an earlier step or nil. `By` is `start`, `data` for a link field, `about` for a note about a record or
  a collection, `words`, `meaning`, or `link` for a link between two notes. A step can have a note that is not in
  `Notes`.
- Compare a `Score` only with others of the same answer.

### Delete a note

`Forget` needs the id and the version of the note, so it cannot delete a newer text. **The history and the backups
still have the text.** Only the owner of the database removes it from the history, with `honk purge`, which does not
change backups.

## Try a pattern

`TryPattern` explains a pattern and tries it on texts and on a field before you use it in a query or in a check. It
changes nothing. This part of the API is a draft, so the names can change.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
got, err := db.TryPattern(context.Background(), `[A-Z][A-Za-z ]*`,
	honkdb.PatternValues("Lamp", "lamp"), honkdb.PatternField("products", "name"))
if err != nil {
	log.Fatal(err)
}
for _, text := range got.Values {
	fmt.Println(text.Fits)
}
fmt.Printf("%d names do not fit\n", got.Column.Breaks)
```

- **The server decides if a text fits.** The package `regexp` can give another result.
- `Parts` explains each part of the pattern. `Start`, `End` and `StopsAt` are places in bytes.
- `StopsAt` is the first character that does not fit. When it is nil and `Fits` is false, the text ends too early.
- `Column` has the numbers of the records that fit, break the pattern or have no value, and at most 20 `Examples`. Its
  `Condition` is the text for a check. An example has the start of the value, and `Cut` tells if there is more.
- **A client with a role of the database gets only the records that it can see.** Others can still break the pattern.
- The client refuses an empty name in `PatternField`. The server takes at most 20 texts with 64 KiB together, and a
  pattern with 1,000 bytes.

## Schema

`Schema` returns the collections, fields and rules as values for a program. `Describe` returns them as a text.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
schema, err := db.Schema(context.Background())
if err != nil {
	log.Fatal(err)
}
for _, collection := range schema.Collections {
	if collection.Name != "customers" {
		continue
	}
	for _, field := range collection.Fields {
		fmt.Println(field.Name, field.Type)
	}
}
```

- **The schema has only what the token can see.** A name that is missing there can still be taken.
- `Access` of a collection is `read` or `write`. Take each other text as no right to write.
- `Count` is `nil` when a role shows only some of the records. `IsFiltered` is then true.
- `History` is `nil` when the database keeps no history, and also when `IsHistoryTold` is false: the server does not tell
  it to a role of the database. `Days` is `nil` when the history has no end.
- `Default` is the JSON of the server. For a date, it can be the text `today()`.

## Export

`Export` gives all rows of a query from one moment, without the limit of `Query`. The client keeps one row in the memory.
This part of the API is a draft, so the names can change.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
export, err := db.Export(context.Background(), honkdb.Query{Text: "customers | select id, name"})
if err != nil {
	log.Fatal(err)
}
defer export.Close()
file, err := os.CreateTemp(".", "customers-*.part")
if err != nil {
	log.Fatal(err)
}
rows := csv.NewWriter(file)
for row, err := range export.Rows() {
	if err != nil {
		log.Fatal(err) // Rows are missing. customers.csv does not change.
	}
	if err := rows.Write([]string{fmt.Sprint(row[0]), fmt.Sprint(row[1])}); err != nil {
		log.Fatal(err)
	}
}
rows.Flush()
if err := errors.Join(rows.Error(), file.Close()); err != nil {
	log.Fatal(err)
}
// Only here, all rows are in the file.
if err := os.Rename(file.Name(), "customers.csv"); err != nil {
	log.Fatal(err)
}
fmt.Println("customers.csv is complete")
```

**The rows are complete only when the loop ends without an error.** When you save them, wait for this end before you use
them. The example writes to a temporary file and gives it the right name at the end. A connection that breaks, a missing
row and an error of the server are an error in the last step of the loop.

- `Columns` and `Types` are there before the loop. A row has the values of a row of `Query`.
- The rows are for one loop. A second loop gets an error.
- A loop that stops early closes the connection. Call `Close` for an export without a loop.
- An export takes at most 11 minutes, with the work of your program between two rows. `WithTimeout` does not change this,
  and a context can make it shorter. The server ends an export when the program takes no row for 30 s.
- A token can have one export at a time. A second one waits 10 s, and then the error is `ErrBusy`.
- The client refuses `MaxRows` in the query. Use `take` in its text.
- The client repeats an export only before the first line of the answer. Later rows can be from another moment.

## Load

`Load` saves many inserts, updates and deletes in one transaction: all of them, or none. This needs a token with the role
`write`. Labels and new collections in a load are a draft.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// Warning: this adds an order. Try it with the demo shop.
saved, err := db.Load(context.Background(), []honkdb.Change{
	honkdb.Insert("orders", honkdb.Record{"customer": 1, "status": "open"}).Ref("first"),
	honkdb.Insert("items", honkdb.Record{"order": honkdb.Ref("first"), "product": 1, "quantity": 3}),
}, honkdb.LoadReason("import"))
if errors.Is(err, honkdb.ErrUnknownOutcome) {
	log.Fatal("The load can be saved or not. Look before you send it again.")
}
if err != nil {
	log.Fatal(err)
}
_, isTold := saved.Refs.Get()
fmt.Println(saved.Inserted, isTold)
```

- `Ref("first")` as a method gives a label to the new record of an insert. `honkdb.Ref("first")` as a value links to
  this record. The insert with the label must come first.
- `saved.Refs.Get()` returns the id of each label. A label without an id has a record that the token cannot read.
- **When `isTold` is false, the load is saved. Do not send it again.** This happens when the server repeats the answer to a
  load with a key. Then find the ids with a query, through a field that has a different value for each record.
- `LoadCreate` makes a new collection in the same transaction. It takes the members of the operation `create_collection`.
  The client refuses an empty definition.
- `DryRunLoad` checks the load and saves nothing.
- `Position()` of an error is the number of a line. The first change is in line 2.
- A load has the time of a file. `LoadBytes` of `Info` is the most bytes that this server takes, and `RequestBytes` the
  same for the other calls.
- What [When the answer is lost](#when-the-answer-is-lost) says about a write is also true for a load.

## Files

**This example works only one time with each database**, because it makes the collection `documents` first. It needs a
token with the role `write`. It saves a record with a file, reads the file again and writes it to `bill.txt`, which must
not exist.

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
// This makes the collection documents, so it works one time with a database.
documents := honkdb.Operation("create_collection", map[string]any{
	"collection": "documents",
	"fields": []any{
		map[string]any{"name": "title", "type": "string"},
		map[string]any{"name": "scan", "type": "file"},
	},
})
scan := honkdb.NewFile{Name: "march.txt", Content: []byte("24.50 EUR\n")}
bill := honkdb.Insert("documents", honkdb.Record{"title": "Bill of March", "scan": scan})
saved, err := db.Write(context.Background(), []honkdb.Change{documents, bill}, nil)
if err != nil {
	log.Fatal(err)
}
file, err := db.DownloadFile(context.Background(),
	honkdb.FilePlace{Collection: "documents", ID: *saved.InsertedIDs[0], Field: "scan"})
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

`DownloadFile` returns the bytes and saves nothing. `file.Name` comes from the person who saved the file, so do not
use it as a path.

`UploadFile` saves a file in a record that exists. It refuses a name that could be a path, and a name with invisible
characters. The name goes into a header and not into the address, because a proxy can write addresses to its log.

### Replace only the file that you read

`UploadFile` replaces each file that is there. `UploadFileExpecting` with `ExpectFile` replaces only the file with this
hash. This example needs the record of the example before it:

```go
db, err := honkdb.New("http://127.0.0.1:7600", os.Getenv("HONK_TOKEN"))
if err != nil {
	log.Fatal(err)
}
defer db.Close()
place := honkdb.FilePlace{Collection: "documents", ID: 1, Field: "scan"}
read, err := db.DownloadFile(context.Background(), place)
if err != nil {
	log.Fatal(err)
}
paid := honkdb.NewFile{Name: "march.txt", Content: append(read.Content, "paid\n"...)}
_, err = db.UploadFileExpecting(context.Background(), place, paid, honkdb.ExpectFile(read.SHA256))
if errors.Is(err, honkdb.ErrRecordChanged) {
	log.Fatal("Another client changed the file. Read it again.")
}
if err != nil {
	log.Fatal(err)
}
```

- `ExpectNoFile()` is for a field without a file. When a file is there, the server saves nothing.
- When another file is there, the error is `ErrRecordChanged`, and nothing was saved.
- After `ErrUnknownOutcome`, the file can be saved or not. The client never sends an upload again. Download the file and
  compare its hash.
- The hash is the SHA-256 of the content, as 64 characters. A `FileInfo` in the result of a query has it too. The
  comparison looks only at the content, and not at the name or the type of the file.
- `SHA256` is empty when the server does not tell it. The client refuses an empty hash in `ExpectFile`, and sends nothing.
- An earlier server does not know the comparison. It refuses the upload with `ErrRequest` and saves nothing.
- **Keep a hash as private as the file.** A person who has the hash can check a guess of the content, such as each amount
  in a short bill. The client sends it in a header and not in the address, and shows it in no error.

`DownloadFile` compares the content with the hash that the server sends. When they are different, it returns no file, and
the error is `ErrProtocol` with the code `file_hash_mismatch`.

To remove a file only if it is the one that you read, use `Expect` with the hash:

```text
honkdb.Update("documents", 1, honkdb.Record{"scan": nil}).Expect(honkdb.Record{"scan": read.SHA256})
```

## Errors

Each error is an `*Error` and has one kind. Compare the kind with `errors.Is`:

| Kind | Meaning |
| --- | --- |
| `ErrConfig` | the address, the token or an option is not valid. Nothing was sent |
| `ErrRequest` | the client or the server refused the input. Nothing was saved |
| `ErrRolesCanUse` | roles of the database would see or write a new field, see [Add a field](#add-a-field). Nothing was saved. This error is also an `ErrRequest` |
| `ErrNoteExists` | the topic of a note has another text, see [Save a note](#save-a-note). Nothing was saved. This error is also an `ErrRequest` |
| `ErrRecordChanged` | a record does not have the values or the file that the write expects. Nothing was saved |
| `ErrAuth` | the token is not valid, or its role does not permit the call |
| `ErrConnection` | there is no connection, or it broke. A write was not sent |
| `ErrTimeout` | there was no answer in time, or the context stopped the call. No write was saved |
| `ErrBusy` | the server has no place for the call now. Nothing was saved |
| `ErrServer` | the server failed. After a write, this is only a full disk, and nothing was saved |
| `ErrProtocol` | the answer is not one of this API, or it is too large |
| `ErrUnknownOutcome` | a write was sent, and there is no clear answer. **It can be saved** |
| `ErrSavedAnswerUnavailable` | the write is saved, but the server cannot show its answer. Do not send it again, see [Repeat a write safely](#repeat-a-write-safely) |

- `Code` is the reason for programs, such as `not_unique`. Four codes come only from the client. `repeated_name` is for
  an answer with an object that has a name two times, because two programs can read it in two ways. `answer_too_large`
  is for an answer over a [limit](#limits) of this client. `request_check_failed` is for an answer that has no proof
  that it is for this request, see [Connection](#connection). `file_hash_mismatch` is for a download whose content does
  not have the hash that the server sent.
- `RequestID` finds the call in the log of the server.
- `Position()` is the number of the change, or of the line in a [load](#load), and `Span()` is the wrong part of the query.
- The text of an error has no value, no token and no address.
- `ServerMessage()` and `ServerHint()` return the text of the server. It can have names of collections, fields and
  choices, and names from your request. Do not log it, and do not show it to other people.

After a write, only an answer of the server itself with a code that this version knows tells that nothing was saved.
Each other answer, such as a `503` of a proxy, is `ErrUnknownOutcome`.

A later server can send a code that this version does not know. For a read, the kind then comes from the status. After a
write, a code that this version does not know gives `ErrUnknownOutcome` with every status. The write can be saved, so
look at the data before you send it again. `Code` has the code.

A log with `fmt` or `log/slog` shows only a summary of a query, a record or a result, with two exceptions:

- **JSON shows the values.** So a log that writes your own struct as JSON also writes a `Result` in it.
- `%+v` of your own struct shows the values of a `Query`, `Record` or `Result` in a field whose name starts with a small
  letter.

## Connection

- `http://` works only for this computer: `127.0.0.1` or `[::1]`. For each other server, use `https://`.
- The client connects to `localhost` as `127.0.0.1`, never `::1`.
- Use plain `http` only on the same computer, and start the server before the client. On a computer that other people
  use, don't leave a client running while the server is stopped.
- The client always checks the certificate, and no option turns this off. For a certificate of your own authority, give
  the certificate of the authority to `WithRootCAs`. The client then trusts only this one, and not those of the system.
- It follows no redirect. It uses no proxy, also when a variable such as `HTTPS_PROXY` names one.
- Many goroutines can share one `Client`. Make one, and call `Close` at the end.
- The context of a call can stop it, also while it waits for the server.

Each request has a new random value in the header `Honk-Request-Check`, and the server sends it back. The client
refuses an answer without this value, because it can belong to another request. It repeats a read one time on a new
connection. HonkDB 0.2.0 and later versions send the value. The client does not work with a server that does not. The
value does not show who the server is. The certificate of `https` does that.

The client uses a connection again, but not that of an export. With `WithReuseConnections(false)`, each request gets a
new connection. This is slower.

`Health` tells if the server runs, and `Ready` if it can answer queries. They do not send the token.

## Limits

| Limit | Value |
| --- | --- |
| Time for a connection, and again for its TLS handshake | 5 s, or `WithConnectTimeout` |
| Time for a call with its repetitions, and for all runs of `Edit` | 40 s, or `WithTimeout` |
| Time for a call with a file, and for a load | 150 s, or `WithTimeout` |
| Time for an export | 11 minutes |
| Connections | 64 |
| Size of a request | 4 MiB, or 1 MiB on a server with less than 512 MiB of memory |
| Records that one write reads and writes, counted by the server | 128 MiB |
| Time in which the server starts the changes of one write | 30 s |
| Size of a file | 25 MiB |
| Size of a load | 256 MiB, or `LoadBytes` of `Info` |
| Size of one row of an export | 9 MiB |
| Size of an answer | 17 MiB |
| Rows, columns and values in the answer to a query | 100,000, 10,000 and 4,000,000 |
| Field values in the answer to a history, a write or a `DryRun`, with the types of the fields | 1,000,000 |
| Entries of a history, notes and steps of a `Recall`, and records of one change or a `DryRun` | 10,000 |
| Names in one object of an answer, but not in a `json` value or the labels of a load | 10,000 |
| Parameters of a query | 1,000 |
| Values in the list of a parameter | 10,000 |
| Runs of the function of `Edit` | 5 |
| Lists and objects inside of each other, in a request | 64 levels |
| Lists and objects inside of each other, in an answer | 131 levels |

The server can send an answer that is over a limit of the client. The client then returns no part of it, and the error
is `ErrProtocol` with the code `answer_too_large`. Ask for fewer rows, fields or entries. After a write, the error is
`ErrUnknownOutcome` with the same code, and the changes can be saved.

When a write needs more than 128 MiB or 30 s, the server saves nothing. The error is `ErrRequest` with the code
`write_too_large`. Send fewer changes in one call. A record counts each time that a change reads or writes it, also for
`expected`, a trigger, a role and the history.

The client repeats a read at most two times: after a broken connection, and after the status 429 or 503 when the answer
has the header `Retry-After`. It waits for the time in this header, at most 10 s, and never longer than the time of the
call. The reads are `Info`, `Schema`, `Describe`, `Query`, `History`, `Recall`, `DownloadFile`, `Health` and `Ready`. A busy
server is an answer for `Ready`, so this call does not wait for it. It also
repeats an [export](#export) that has not started. The client repeats no upload, no backup, no `Remember`, no `DryRun` and
no `DryRunLoad`, and a write only
with [`WithWriteKeys(true)`](#repeat-a-write-safely). `Edit` makes a new write after it has read the record again, and
only when the server told that the earlier one saved nothing.

## Tests

```bash
scripts/check.sh /path/to/go /path/to/honk
```

The first argument is the program `go`, and the second is the program `honk`. The script downloads nothing. It runs
the checks of the code and all tests, and fails when a test did not run.

The examples come from [example_test.go](../example_test.go). A test runs them against a server with the demo
shop, and another one compares them with this page.
