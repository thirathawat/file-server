# file-server

[![CI][ci-badge]][ci]
[![License: MIT][license-badge]](LICENSE)

`file-server` is a command that shares a directory over HTTP. People can open the
files in a browser, or download and upload them with `curl` and similar tools. It's
written in Go, implements HTTP/1.1 itself, and uses only the standard library.

Use it to try out a static website, or to move files between machines on a network
that you trust. It has no passwords and no encryption. For what else it leaves out,
see [Limitations](#limitations).

## Before you begin

Install the following tools on Linux or macOS:

*   [Go](https://go.dev/doc/install) 1.27.5 or later.
*   [`curl`](https://curl.se/), to send requests in the examples. The server itself
    doesn't need it.

## Get started

1.  Install the command:

    ```sh
    go install github.com/thirathawat/file-server@latest
    ```

    Go installs it in `$(go env GOPATH)/bin` unless you set `GOBIN`. Make sure
    that the directory is in your `PATH`.

1.  Create a directory with a file, and share it:

    ```sh
    mkdir shared
    echo 'Hello from file-server' > shared/hello.txt
    file-server -dir shared
    ```

    The server listens on `127.0.0.1:8080`, so only programs on the same machine can
    connect. It writes its log to standard error.

1.  In another terminal, download the file:

    ```sh
    curl http://127.0.0.1:8080/hello.txt
    ```

    The output is the following:

    ```none
    Hello from file-server
    ```

1.  To see the list of files, open <http://127.0.0.1:8080/> in a browser.

1.  To stop the server, press Control+C in its terminal. Downloads and uploads that
    are still running get 5 seconds to finish.

## Options

The command accepts the following options:

| Option | Default | Description |
| --- | --- | --- |
| `-dir` | `.` | Directory to share |
| `-listen` | `127.0.0.1:8080` | Address and port for clients |
| `-writable` | Off | Lets clients create and replace files. See [Upload files](#upload-files) |

### Share with other machines

The server shows **every** file in the directory and its subdirectories, including
hidden ones such as `.env` and `.git`. Before you let other machines connect, make
sure that the directory has nothing that others must not see.

To accept clients from other machines on port 8080, run the following command:

```sh
file-server -dir shared -listen 0.0.0.0:8080
```

Everyone who can reach the port can then read the files. A symbolic link works only
if it's relative and its target is in the shared directory too.

## Download files

*   **Directories.** If a directory has a file with the name `index.html`, the server
    sends that file. Otherwise, it sends a list of the files.
*   **Interrupted downloads.** To continue one, run the same `curl` command again with
    `-C -`:

    ```sh
    curl -C - -O http://127.0.0.1:8080/large.zip
    ```

    If the file changed on the server meanwhile, the result is a mix of both
    versions, because `curl` doesn't check that. In this case, delete the partial file
    and start again.
*   **Compression.** The server compresses text, JSON, SVG, and similar files with gzip
    if the client accepts that. For `curl`, add the `--compressed` option.
*   **Unchanged files.** The server sends the `ETag` and `Last-Modified` fields, so
    browsers don't download an unchanged file again.

## Upload files

With the `-writable` option, everyone who can reach the server can create and replace
files. They can't delete files or create directories.

1.  Start the server with the option:

    ```sh
    file-server -dir shared -writable
    ```

1.  In another terminal, create a file and upload it:

    ```sh
    echo 'My notes' > notes.txt
    curl -T notes.txt http://127.0.0.1:8080/
    ```

    The output is the following:

    ```none
    201 Created
    ```

If the file already exists, the server replaces it, and `curl` prints nothing. The old
file stays available until the whole new one has arrived, so a broken connection
doesn't damage it. The new file keeps the permissions of the old one.

To avoid replacing the work of others, send a condition with the upload:

| Field | The server stores the file only if |
| --- | --- |
| `If-None-Match: *` | No file has this name |
| `If-Match: "<etag>"` | The file still has this `ETag` |

For example, the following command doesn't replace an existing file:

```sh
curl -T notes.txt -H 'If-None-Match: *' http://127.0.0.1:8080/
```

If the condition isn't true, the output is `412 Precondition Failed`.

## Limitations

*   Connections aren't encrypted, and there are no passwords. To share files on a
    network that you don't trust, put a server in front that provides both.
*   The server doesn't check which website a request comes from. While it's running, a
    malicious website that you visit might get access to the files through your
    browser, with a technique called DNS rebinding.
*   Uploads have no size limit, so they can fill the disk.
*   If the server crashes during an upload, a file with a name that starts with
    `.upload-` remains in the directory. You can delete it.
*   An upload to a symbolic link to a file replaces the link, not the file that it
    points to.
*   The server recognizes a new version of a file by its size and the time of its last
    change. If a program replaces a file and keeps both, clients can't notice that.
*   The number of clients at the same time can be at most about a quarter of the
    number of files that a process can open. More clients wait until others leave. To
    see that number of files, run `ulimit -Hn`. If the output is `unlimited`, as on
    macOS by default, run `sysctl kern.maxfilesperproc` instead.
*   The server closes a connection if the client sends or receives nothing for 60
    seconds. It also drops clients that receive less than about 550 bytes per second.
*   A request without its body can have up to 32 KiB.
*   The server supports HTTP/1.0 and HTTP/1.1, but not HTTP/2. If a client asks for
    several parts of a file in one request, it gets the whole file.
*   The server doesn't run on Windows.

## Contribute

To report a bug or suggest a change, [open an issue][issues]. To work on the code,
see [Contribute to file-server](CONTRIBUTING.md). To report a vulnerability, follow
the [security policy](SECURITY.md).

## License

This project is available under the [MIT License](LICENSE).

[ci]: https://github.com/thirathawat/file-server/actions/workflows/ci.yml
[ci-badge]: https://github.com/thirathawat/file-server/actions/workflows/ci.yml/badge.svg?branch=main
[issues]: https://github.com/thirathawat/file-server/issues
[license-badge]: https://img.shields.io/badge/license-MIT-blue.svg
