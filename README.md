# LobsterDB for Go

A client for a [LobsterDB](https://github.com/Alexander-Tyagunov/LobsterDB) server.
It uses only the standard library, and needs Go 1.26.12 or a later 1.26, or Go 1.27.5 or later.

There is no release yet, and the names can change until then.

- [Guide](docs/guide.md): queries, values, writes, files, errors, connections and limits, with examples that a test runs.
- [COMPATIBILITY.md](COMPATIBILITY.md): the versions in the tests, and what is not tested.
- [SECURITY.md](SECURITY.md): how to report a problem.
- [CHANGELOG.md](CHANGELOG.md): what changed.

This runs all checks and downloads nothing:

```bash
scripts/check.sh /path/to/go /path/to/lobster
```
