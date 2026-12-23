# Contribute to file-server

Bug reports, suggestions, and pull requests are welcome. Before you start a
large change, [open an issue][issues] to discuss it.

## Set up the project

1.  Install the following tools on Linux or macOS:

    *   [Go](https://go.dev/doc/install), at the version in [`go.mod`](go.mod)
        or later.
    *   [golangci-lint][golangci-lint], at the version in
        [`ci.yml`](.github/workflows/ci.yml).
    *   `make`. On Linux, also install a C compiler, which the race detector in
        `make test` needs.

1.  Clone the repository:

    ```sh
    git clone https://github.com/thirathawat/file-server.git
    cd file-server
    ```

## Code layout

The following table describes the packages:

| Package | Responsibility |
| --- | --- |
| `main` | Reads the options, and starts and stops the other parts |
| `internal/server` | Accepts clients, limits their number, and drops the silent ones |
| `internal/http1` | Reads requests and writes responses in [HTTP/1.1][http1] |
| `internal/files` | Finds, sends, and stores files, and decides the status of a response |

The `http1` package doesn't depend on the others. The `server` and `files` packages
don't depend on each other: `main` passes the function that answers requests from
`files` to `server`.

## Make a change

1.  Add a test that fails without your change.
1.  Make the change. Use only the standard library, and use `net/http` only in tests.
1.  If the behavior or an option changes, update the [README](README.md).
1.  Run the same checks as CI:

    ```sh
    make test
    make lint
    make vuln
    ```

1.  Open a pull request that explains what changes and why.

If you change how `internal/http1` reads requests, also run its fuzz test for a
while:

```sh
go test -fuzz=FuzzReadRequest -fuzztime=1m ./internal/http1
```

[golangci-lint]: https://golangci-lint.run/docs/welcome/install/
[http1]: https://www.rfc-editor.org/rfc/rfc9112.html
[issues]: https://github.com/thirathawat/file-server/issues
