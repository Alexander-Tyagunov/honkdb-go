# Changelog

## 0.1.0

The first version of the client, for HonkDB 0.2.0 or later and version 1 of its API:

- Queries with parameters, writes, a test run of a write, the history, files, a backup and the description of the
  database.
- `Edit` and `Expect`: a change that does not replace what another client wrote in the meantime.
  An `expected` without a value is an error, also in an `Operation`.
- `AddFields`: new fields for a collection that has records. A dry run tells which roles of the database would get them.
  Without the decision of a person in `RolesCanUse`, the error is `ErrRolesCanUse`. `AddedFields` and `SecondLinks` of
  a write and a dry run are "not told" when the answer does not have the new fields.
- `RenameField` and `RenameCollection`. A dry run tells which rules, links and roles change. An old name stays reserved:
  only `ReuseNames` with a token that has the role `admin` uses it again. HonkDB 0.2.0 without this part and earlier
  versions cannot open the database after the first rename.
- `Client.Remember`, `Client.Recall` and `Client.Forget`: notes that agents and people save for each other. `Remember`
  and `Forget` also go into a `Write` together with other changes. `ErrNoteExists` tells that the topic has another
  text. `NoteLinks` names other notes, and `NoteVector` with `RecallVector` compares meanings from a model of the
  program. A note is sent one time, also with keys. HonkDB 0.2.0 without this part and earlier versions cannot open the
  database after the memory is made.
- `TryPattern`: the server explains a pattern and tries it on texts and on a field. It is a draft.
- `Schema`: the collections, fields and rules that the token can see.
- `Export`: all rows of a query, one after the other. An export that is not complete ends with an error. It is a draft.
- `Load` and `DryRunLoad`: many changes in one transaction. `Ref` links to a record that is new in the same load, and
  `LoadCreate` makes a new collection. Labels and new collections are a draft.
- `RequestBytes` and `LoadBytes` of `Info`: the most bytes that the server takes.
- `ErrSavedAnswerUnavailable`: the write is saved, and the server cannot show its answer again.
- `SchemaKept` after an `Undo`, `Note` after erased data, and `Renamed` in an entry of the history.
- `UploadFileExpecting` with `ExpectFile` or `ExpectNoFile` replaces only the file that the program read.
- `SHA256` of a file in a result and in a download. A download with another content is an error with the code
  `file_hash_mismatch`.
- `Info`: the version of the server, the changes of the schema that it can do, and if it has a memory.
- `Other` of a write and a dry run has the members of the answer that this version does not read.
- After a write, a code that this version does not know gives `ErrUnknownOutcome` with every status.
- Connections with `https`, and with `http` only on the same computer.
- An error for each result that is not clear, and no repeated write by default.
- An answer over a limit of the client has the code `answer_too_large`, and the error tells the limit.
- No write, file or backup is sent after the time limit of its call, also when the computer was asleep in between.
- `WithWriteKeys(true)`: the client can send a write again after a lost answer, and the server saves it only one time.
  `Replayed` tells that the answer is a repeated one. HonkDB 0.1.0 cannot open the database after the first write
  with a key.
- `InsertedIDs` of a write has pointers. An entry is `nil` when a repeated answer does not tell the id.
- An id must be from 1 to 9223372036854775807 and without a zero or a sign in front, in a request and in an answer.
- An answer can have 131 levels of lists and objects, and its number of levels does not change the time to read it.
- The client knows the codes `already_used`, `role_in_use` and `wrong_signature` of HonkDB. A write with one of them
  saved nothing.
- `Content` reads the content of a website, which is a draft in HonkDB. `Write` and `DryRun` take its operations, and
  their results have `Content`. Before, the client refused the `expected` of `publish`, `go_back` and `set_type`.
- The client knows the operations `set_settings` and `delete_settings` for the content of a website, and the codes
  `no_content` and `content_exists`. Before, it refused the `expected` of `delete_type`.
- A note can be about one record, with `NoteAbout` and `NoteRecord`, and name its proof with `NoteCites`. `Recall` takes
  `RecallRecord`, `RecallIDs` and `RecallSteps`, and `Steps` in the result tells how it came to each note.
