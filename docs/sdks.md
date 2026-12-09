# Client SDKs

The SDKs share the same Protobuf protocol. Applications define their own
workflow, tickets and state. Each client verifies the expected owner,
then exposes publish, cursor-based poll, access to the producer's own
messages, permission queries and the event catalog.

| SDK | Transports | ML-DSA-65 client credentials | Strict post-quantum WSS |
| --- | --- | --- | --- |
| [Rust](../crates/mynofy-client) | Direct WSS, Unix, owner tunnel | Yes | Yes |
| [Python](../sdks/python/README.md) | Direct WSS, Unix | Yes, with an ML-DSA-capable `cryptography` backend | Python 3.15 with OpenSSL 3.5+ |
| [Go](../sdks/go/README.md) | Direct WSS, Unix | Yes | Yes, with Go 1.27.4 or later |
| [Java](../sdks/java/README.md) | Direct WSS, Unix | Use the CLI for ML-DSA-65 | Use the CLI for the strict profile |
| [Bash](../sdks/bash/README.md) | Direct WSS, Unix, owner tunnel via the CLI | Yes | Yes |
| [C](../sdks/c/README.md) | Direct WSS, Unix, owner tunnel via Rust | Yes | Yes |

For certificates, trust bundles and migration order, see
[Post-quantum security](security.md#post-quantum-target-for-v100).

<a id="gemeinsame-grundoperationen"></a>

## Common operations

Clients initiate key rotation with the current credential and keep the stable
client ID on success. A lost response can leave the mutation outcome unknown.
Clients check the result using a fresh connection before deciding whether to
repeat a mutation. [Client authentication](client-auth.md) · [Key rotation](key-rotation.md)

The [wire conformance vectors](../protocol/conformance/sdk-v1.json) cover
typed events, integer boundaries, framing, and authentication and rotation
transcripts. SDK integration tests also exercise a running Rust service.

<a id="verifizierter-python-umfang"></a>

## Python

The asyncio SDK depends on `protobuf`, `websockets` and `cryptography`.
Generated bindings ship in the package. Run
[`scripts/test-python-sdk.sh`](../scripts/test-python-sdk.sh) for the real
Unix and WSS integration suite.

<a id="verifizierter-go-umfang"></a>

## Go

The Go SDK requires Go 1.27.4 or later. Cryptography and TLS use the Go
standard library. Run [`scripts/test-go-sdk.sh`](../scripts/test-go-sdk.sh)
for the race detector and Rust interoperability tests.

<a id="verifizierter-java-umfang"></a>

## Java

The native Java 17+ SDK supports Ed25519 login and key rotation. Use an
argument list with `ProcessBuilder` to invoke the standalone mynofy CLI
for a strict owner. Run
[`scripts/test-java-sdk.sh`](../scripts/test-java-sdk.sh) for the native SDK.

<a id="verifizierter-bash-umfang"></a>

## Bash

The Bash library calls the Rust CLI. Convenience commands open a session
per operation. Batch mode processes several JSONL commands over one
connection. Run [`scripts/test-bash-sdk.sh`](../scripts/test-bash-sdk.sh)
for integration and shell behavior tests.

<a id="verifizierter-c-umfang"></a>

## C

The C11 SDK exposes the Rust client through shared and static libraries.
Use `mynofy_key_generate_algorithm` with `"ml-dsa-65"` to create a
post-quantum client credential. Run [`scripts/test-c-sdk.sh`](../scripts/test-c-sdk.sh)
for the Rust FFI tests and the separately compiled C consumer.
