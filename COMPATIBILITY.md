# Compatibility

| | Version |
| --- | --- |
| LobsterDB in the tests | 0.2.0, not released, commit `aaf901aabf015ad8914a84c245e9c054a3597d2352df72631345b62edba7997c` |
| [Cases of LobsterDB for each client](conformance/cases/README.md) | 1.6, from the same commit |
| Version of the API | 1 |
| Go | 1.26.12, 1.27.5 |
| System | macOS on Apple silicon |

Use LobsterDB 0.2.0 or later. It sends back the header `Lobster-Request-Check`, and the client refuses each answer
without it. Some builds with the number 0.1.0 do this too, but they do not read each `float` exactly.

Some builds with the number 0.2.0 do not have these parts yet:

| Part | With an earlier build |
| --- | --- |
| `AddFields` | the server refuses it with `ErrRequest`. `Info` tells if the server can do it |
| `ExpectFile` and `ExpectNoFile` | the server refuses the upload with `ErrRequest`, and saves nothing |
| `SHA256` of a file | it is empty, and a download is not compared |

With `WithWriteKeys(true)`, the client writes keys into the database when the server supports them. After the first one,
LobsterDB 0.1.0 cannot open the database. The option is off by default.

## Not tested

- Linux and Windows.
- An installation with `go get`, because there is no release.
- A database or an answer over the internet. The tests use servers on the same computer.
- The list of known vulnerabilities. No tool compared it with this code yet.
