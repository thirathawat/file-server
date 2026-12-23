# Security policy

## Supported versions

Security fixes apply to the latest version only.

## Report a vulnerability

Don't open a public issue for a security vulnerability. Instead,
[report it privately on GitHub][report]. In the report, include the following
information:

*   The version that you use.
*   The steps to reproduce the problem.
*   What an attacker can do.

A client must not be able to do the following. Report any way to do so.

*   Read or change files outside the shared directory.
*   Change files if the server runs without the `-writable` option.
*   Stop the server.

The server doesn't encrypt connections, ask for passwords, limit the size of uploads,
or prevent DNS rebinding, as described in [Limitations](README.md#limitations).
Reports about the lack of these features aren't treated as vulnerabilities.

[report]: https://github.com/thirathawat/file-server/security/advisories/new
