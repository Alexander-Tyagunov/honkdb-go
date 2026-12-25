# Changelog

## Unreleased

The first version of the client, for LobsterDB 0.2.0 or later and version 1 of its API:

- Queries with parameters, writes, a test run of a write, the history, files, a backup and the description of the
  database.
- `Edit` and `Expect`: a change that does not replace what another client wrote in the meantime.
  An `expected` without a value is an error, also in an `Operation`.
- Connections with `https`, and with `http` only on the same computer.
- An error for each result that is not clear, and no repeated write by default.
- An answer over a limit of the client has the code `answer_too_large`, and the error tells the limit.
- No write, file or backup is sent after the time limit of its call, also when the computer was asleep in between.
- `WithWriteKeys(true)`: the client can send a write again after a lost answer, and the server saves it only one time.
  `Replayed` tells that the answer is a repeated one. LobsterDB 0.1.0 cannot open the database after the first write
  with a key.
- `InsertedIDs` of a write has pointers. An entry is `nil` when a repeated answer does not tell the id.
- An id must be from 1 to 9223372036854775807 and without a zero or a sign in front, in a request and in an answer.
- An answer can have 131 levels of lists and objects, and its number of levels does not change the time to read it.
