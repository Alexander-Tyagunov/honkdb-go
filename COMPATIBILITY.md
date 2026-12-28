# Compatibility

| | Version |
| --- | --- |
| HonkDB in the tests | 0.2.0, not released, commit `0b3d48dad8311a0af79af78004641af5276a948796ba4181f2dfb8cfe4fa3041` |
| [Cases of HonkDB for each client](conformance/cases/README.md) | 1.26, from the same commit |
| Version of the API | 1 |
| Go | 1.27.5. Before the rename to HonkDB, also 1.26.12 |
| System | Linux on x86-64, without the tests that need IPv6. Before the rename to HonkDB, macOS on Apple silicon |

Use HonkDB 0.2.0 or later. It sends back the header `Honk-Request-Check`, and the client refuses each answer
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
HonkDB 0.1.0 cannot open the database. The option is off by default.

After the first rename in a database, only a HonkDB that can rename opens it. This is so with each client.

After the memory is made, with `create_memory` or the first note of a token with the role `admin`, only a HonkDB with
this part opens the database. This is so with each client.

## Not in this client yet

- The content of a website: the address `/v1/content`. A write can have the operations for it.
- In a recall: `record`, `ids` and `steps`. In a note of an answer: `record` and `cites`.

## Not tested

- Windows.
- An installation with `go get`, because there is no release.
- A database or an answer over the internet. The tests use servers on the same computer.
- The list of known vulnerabilities. No tool compared it with this code yet.
