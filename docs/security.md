# Security model

mynofy uses explicit client registration, owner-controlled topic permissions, and
separate trust for clients and service peers. There is no anonymous topic access
or automatic enrollment of a key simply because a client can connect.

<a id="post-quantum-target-for-v100"></a>

## Post-quantum security in v1.0.0

| Boundary | Post-quantum profile |
| --- | --- |
| Direct WSS and every TLS layer of a tunnel | TLS 1.3 with hybrid X25519+ML-KEM-768 key establishment and ML-DSA-65 certificate signatures |
| Peer links | The same TLS profile with mutual authentication and ML-DSA-65 service and CA certificates |
| Client login and key rotation | ML-DSA-65 proof of key possession on WSS and Unix sockets |

Set `service.require_post_quantum: true` to enforce the profile at an owner.
For WSS and peer links, provide ML-DSA-65 certificates and private keys with
the same DNS/IP SANs and key usages as the [existing topology](service-network.md).
Peer certificates need both `serverAuth` and `clientAuth`. Use a private
ML-DSA-65 CA and separate leaf keys for each service. Provision the CA to
clients and peers through their usual CA settings. Rust and Go clients
select the strict TLS profile when their explicit CA bundle contains an
ML-DSA-65 root and reject mixed classical and ML-DSA-65 trust bundles.
The strict TLS path verifies the peer or owner name and the certificate chain.

Explicit CA files must be regular files of at most 1 MiB. In these files,
each `-----BEGIN CERTIFICATE-----` and
`-----END CERTIFICATE-----` marker must be on its own line. Rust, Go and Python
accept LF and CRLF line endings and blank lines in certificate bodies.
They reject markers with indentation, a byte order mark, or trailing text
or whitespace. A malformed certificate block
rejects the entire bundle before TLS profile selection.
[PEM format](https://www.rfc-editor.org/rfc/rfc7468.html#section-2)

Asynchronous Rust clients prepare the explicit CA on a blocking worker
with a separate ten-second timeout. The Python SDK prepares its TLS context
on a worker with a separate wait of up to the configured connection timeout.
A timed-out or cancelled call can return while its worker finishes an
already-started filesystem operation.

Compatibility mode remains the default. It prefers hybrid key exchange on
the Rust TLS paths and accepts registered Ed25519 and ML-DSA-65 credentials.
Enable strict mode after updating the clients and all TLS layers on the
path. A strict Unix owner applies the client credential rule even without
TLS. Python supports native ML-DSA-65 credentials with a suitable
`cryptography` backend. Its strict WSS path requires Python 3.15 with
OpenSSL 3.5 or later. Java 17 users can use the CLI for the strict profile.
[SDKs](sdks.md)

The listener is shared by direct WSS clients and incoming peers. An
ML-DSA-65-only `service.tls.peer_ca_file` selects strict TLS for that whole
listener, including connections from direct clients. Switch the listener
certificate, the peer CA, and the affected clients' trusted CAs together.
An ML-DSA-65-only `upstream.trust.ca_file` likewise selects strict mTLS
for that outgoing link and requires a local ML-DSA-65 certificate. With
`service.require_post_quantum: false`, the owner can still authenticate
registered Ed25519 application credentials over such a connection during
migration. `mynofy check-config` validates the configuration structure.
Startup loads and verifies the configured TLS material.

### Migrate a client

Upgrade the owner and client in compatibility mode. Keep the expected
stable client ID and rotate with the existing credential on a protected
Unix socket or authenticated WSS.

```sh
mynofy rotate --socket /path/mynofy.sock --owner local \
  --key old.pk8 --new-key pq.pk8 --algorithm ml-dsa-65 --client-id "$CLIENT_ID"
mynofy client --socket /path/mynofy.sock --owner local \
  --key pq.pk8 --client-id "$CLIENT_ID"
```

A successful rotation changes the registered token while preserving
`client_id`, topic permissions and ownership of existing messages.
Keep both key files until the result is confirmed. Owners reject
rotation from ML-DSA-65 to Ed25519. For a new identity, use
`mynofy keygen --out pq.pk8 --algorithm ml-dsa-65` and register its public key.

Before the migration, keep a stopped-service copy of the v0.5 configuration and
security store if you need to roll back. After introducing ML-DSA-65 credentials,
a v0.5 server cannot open the migrated security state. Restoring a pre-migration
copy also restores its old permissions, key registrations and revocation state.

### Provision a service certificate

This example uses OpenSSL 3.5 or later. Run the CA commands in a protected
directory and keep `ca.key` on the signing host. Issue a separate leaf for each
service and substitute its real TLS hostname or IP address.

```sh
umask 077
openssl genpkey -algorithm ML-DSA-65 -out ca.key
openssl req -new -x509 -key ca.key -out ca.pem -days 3650 -subj '/CN=mynofy CA' \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign' \
  -addext 'subjectKeyIdentifier=hash'

openssl genpkey -algorithm ML-DSA-65 -out owner.key
openssl req -new -key owner.key -out owner.csr -subj '/CN=owner.example.net'
cat > owner.ext <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=serverAuth,clientAuth
subjectAltName=DNS:owner.example.net
authorityKeyIdentifier=keyid
subjectKeyIdentifier=hash
EOF
openssl x509 -req -in owner.csr -CA ca.pem -CAkey ca.key -CAcreateserial \
  -extfile owner.ext -out owner.pem -days 365
```

Set `service.tls.certificate_file` to `owner.pem` and
`service.tls.private_key_file` to `owner.key`. For peer authentication use the
CA in `service.tls.peer_ca_file`, the upstream trust settings and the appropriate
client CA options. Stage the matching CA and certificates on all hops before
switching clients. [ML-KEM standard](https://csrc.nist.gov/pubs/fips/203/final)
· [ML-DSA standard](https://csrc.nist.gov/pubs/fips/204/final)

## Client identity and authorization

A client owns a registered Ed25519 or ML-DSA-65 keypair. The service stores the public key; a bounded
challenge/proof exchange proves possession of the private key on each connection.
The private key is not sent to the service. The client also checks the expected
logical service ID, in addition to transport certificate verification.

Identity starts from the first public key and remains stable across an authorized
key rotation. Changing keys does not create new ownership or reset rate limits.
A new unregistered identity requires explicit provisioning.

The owner stamps each stored message with `producer_id`, its stable authenticated
client identity. Readers obtain that identity through the protected owner session;
they do not need the sender's current public key to attribute the message. The
producer cannot select or override this envelope field. Application actor numbers
must be checked against it. A payload may contain arbitrary names or IDs, but they
are not authenticated attribution. This is an owner assertion, not a portable
message signature that can be verified independently of the owner. Existing
messages retain their producer identity across key rotation and storage restore.
Interpret the identity within the expected owner context. `producer_id` is required
in full messages (Protobuf field 5); update service and clients together for this
changing v1 prototype. Existing compact RAM and snapshot record layouts are unchanged.

The topic owner grants exact permissions: `publish`, `subscribe`, and
`inspect_own`. There are no implicit wildcard permissions or administrative powers
from client-key possession. ACLs are checked for actual operations; a permission
query is only a snapshot. Removing publish permission prevents new publishes,
including attempts to resend earlier content.

A still-authenticated producer can retain access to its own original active
messages after topic rights are removed. That does not grant access to other
participants' messages, replies, or new publish rights. This is an intentional
ownership rule, not a promise that revoking a topic ACL erases past knowledge.

## Transport boundaries

- **Direct WSS:** TLS 1.3, trusted CA and certificate-name verification, expected
  service ID, then client proof and owner ACL. No plaintext fallback.
- **Local Unix sockets:** restrictive filesystem permissions and peer-UID checks,
  followed by the same client proof and ACL. This mode is for the same OS account;
  processes sharing that account are not isolated security principals at the OS level.
- **Service links:** neighboring services authenticate with CA-based mTLS and
  explicit peer approvals. A service certificate does not confer client rights.
- **Proxied clients:** an inner TLS session terminates at the remote owner, which
  independently authenticates the client. Each owner requires its own registration
  and ACL. Trusting an edge alone does not authorize access at the owner.

The proxy's topic allowlist controls discovery and channel opening. The final
owner enforces the negotiated topic as well as current ACLs. `publish`, `poll`
and `get_permissions` are scoped to that topic. An unfiltered `list_messages`
uses the same scope, and `get_message` returns `not_found` for out-of-scope
messages. Open a separate tunnel for each topic. [Networking](networking.md)

## Administration and operating-system privileges

The admin API uses a separate protected Unix socket. Keep that path accessible
only to the intended local administrator. The client/MCP surface does not expose
admin operations.

Run as an unprivileged account. If a privileged Linux launcher is used, it must
supply both `--run-as-uid` and `--run-as-gid` with an explicit unprivileged target.
The executable drops elevated credentials before creating its runtime or opening
service storage/listeners. There is no `nobody` fallback. Privileged startup is
not supported on macOS.

Do not make runtime socket directories writable by other users. Startup refuses
existing files, symlinks, and stale socket paths rather than overwriting them.
After an abnormal shutdown, verify that no service owns a stale socket before
removing it deliberately.

## Keys, rotation, and limits

Clients initiate bounded key rotation while the old registration remains valid.
The exchange uses a shared secret, encrypted new-key material, and proof of the
new private key before commit. A revoked or fully expired registration requires
reprovisioning. Rotation is not a recovery bypass for a compromised account.

The service applies client rate limits, pre-auth source limits, connection and
channel budgets, payload limits, poll-page limits, and deadlines. These bound
resource use; they are not a guarantee against every form of denial of service.
Use your usual network exposure and host-access controls.

CA-based trust is implemented. SSH-style TOFU and SPKI pinning are not. Incoming
peer blocking and local certificate revocation are available through the admin
API; automatic certificate reload, CRL/OCSP management, and distributed revocation
are not promised. Outgoing trust configuration and certificate-file changes need
an appropriate restart.

## Storage and durability

Content is RAM-only unless a topic opts into manual or periodic snapshots.
Optional content encryption uses one startup secret with per-topic storage policy.
The whole load/decrypt phase finishes before the service accepts clients; there
is no lazy content loading. Encryption does not hide data from the running owner
or protect a compromised process that already holds the secret.

Security state is separate. Changes take effect in RAM immediately and enter an
append-only journal. By default (`security_storage.sync: true`), successful Admin
security mutations and key-rotation commits confirm disk synchronization.
Explicit `security_storage.sync: false` allows asynchronous confirmations;
unsynced changes can then be lost on a crash. Waiting does not hold the core lock. Storage errors do not roll
back RAM changes. See the [security journal guide](security-journal.md).
Content publishing retains its separate durability contract.

## Reporting vulnerabilities

Follow [SECURITY.md](../SECURITY.md). Do not include real private keys, tokens,
production configs, or customer message content in public issues or pull requests.

Operational limits and durability checks are described in the [content storage guide](content-storage.md). Security updates take effect in RAM immediately; durable success confirmations are the default; `security_storage.sync: false` explicitly opts out.

Client sessions now notify their transports when ACL/key/client changes disconnect
them. A blocked response send is cancelled and its transport is dropped without
a graceful flush that could release remaining sensitive bytes. Bytes already
handed to the operating system cannot be recalled. See the
[client authentication](client-auth.md).

Credential rotation disconnects other sessions using the replaced token. Response
sends also observe credential expiry. The CLI synchronizes the new key file and
parent directory before starting remote rotation, and propagates sync failures.
See the [key rotation guide](key-rotation.md).
