# Compatibility

| | Version |
| --- | --- |
| LobsterDB in the tests | 0.2.0, not released, commit `ee6c5cc0e9d56a5d81ddc4c42de4628958a6f6ae848610cf1bf7281753acd209` |
| [Cases of LobsterDB for each client](conformance/cases/README.md) | 1.12, from the same commit |
| Version of the API | 1 |
| Go | 1.26.12, 1.27.5 |
| System | macOS on Apple silicon |

Use LobsterDB 0.2.0 or later. It sends back the header `Lobster-Request-Check`, and the client refuses each answer
without it. Some builds with the number 0.1.0 do this too, but they do not read each `float` exactly.

Some builds with the number 0.2.0 do not have these parts yet:

| Part | With an earlier build |
| --- | --- |
| `AddFields` | the server refuses it with `ErrRequest`. `Info` tells if the server can do it |
| `RenameField`, `RenameCollection` and `ReuseNames` | the server refuses them with `ErrRequest`. `Info` tells if the server can rename |
| `ExpectFile` and `ExpectNoFile` | the server refuses the upload with `ErrRequest`, and saves nothing |
| `Remember`, `Recall` and `Forget` | the server refuses them with `ErrRequest`, and saves nothing. `Info` tells if the server has a memory |
| `TryPattern` | the server refuses it with `ErrRequest` |
| Labels and a new collection in a `Load` | the server refuses them with `ErrRequest`, and saves nothing |
| `SHA256` of a file | it is empty, and a download is not compared |

With `WithWriteKeys(true)`, the client writes keys into the database when the server supports them. After the first one,
LobsterDB 0.1.0 cannot open the database. The option is off by default.

After the first rename in a database, only a LobsterDB that can rename opens it. This is so with each client.

After the memory is made, with `create_memory` or the first note of a token with the role `admin`, only a LobsterDB with
this part opens the database. This is so with each client.

## Not tested

- Linux and Windows.
- An installation with `go get`, because there is no release.
- A database or an answer over the internet. The tests use servers on the same computer.
- The list of known vulnerabilities. No tool compared it with this code yet.
