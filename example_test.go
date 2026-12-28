package honkdb_test

import (
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	honkdb "github.com/Alexander-Tyagunov/honkdb-go"
)

// TestExamples and TestServer_Examples run each example. TestGuideQuotesTheExamples compares the pages with their text.

func Example() {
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
}

func Example_edit() {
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
}

func Example_write() {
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
}

func Example_files() {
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
}

func Example_addFields() {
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
}

func Example_replaceFile() {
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
}

func Example_memory() {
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
}

func Example_tryPattern() {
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
}

func Example_schema() {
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
}

func Example_export() {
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
}

func Example_load() {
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
}

func Example_pages() {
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
}

func Example_publish() {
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
}

func Example_memoryRecord() {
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
}
