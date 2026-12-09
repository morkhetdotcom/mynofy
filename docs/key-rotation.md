<a id="kontrollierter-schlüsselwechsel"></a>

# Client key rotation

The client initiates rotation while its current credential is valid. Rotation replaces the
application credential and preserves the stable identity. TLS keys have a separate lifecycle.
[Protocol frames](protocol.md)

<a id="identität-und-gültigkeit"></a>

## Identity and validity

The stable client ID is derived from the first public key at the first setup: `client:` followed
by `token_id`. It remains the same for all subsequent authorized key changes. The current token
fingerprint, on the other hand, identifies exactly one current key. Display names such as
`codex` are not a property identifier and cannot take over an old identity by re-creation.

Registration and rotation are per owner. The client manages the current private key for each
owner.

The service keeps the assignment of stable identity, current key, validity period and lock
status in the RAM. At the start of the process, the baseline is loaded from the
[configuration file](configuration.md) and the current [security state](security-journal.md) is
restored. By default, the successful commit reply confirms that the updated credential is durable.
Validity and revocation are registration metadata.

A change is only allowed as long as the existing token is still valid and not blocked and the
connection has thus been authenticated. If the token is blocked or has already expired, it must
be re-established via a trustworthy administrative channel. A certificate that has expired or is
revoked and is required for the connection must also not be circumvented by this expiration. A
manual reconnection to an old stable identity is an explicit operator decision, not a right from
the new public key.

<a id="vorgesehener-ablauf-mit-shared-secret"></a>

## Rotation with a shared secret

1. The client requests rotation over the existing authenticated WSS or Unix connection.
2. The opposite office confirms that only one change per identity must be pending at the same
   time. Both sides know a unique change ID and a short period of time.
3. The initiator creates a cryptographic random, one-time shared secret and transmits it
   exclusively through this authenticated, encrypted connection, which does not appear in URLs,
   logs, topic messages or general status queries.
4. The client creates a new key pair. It first keeps the old key locally and encrypts the new
   public key with authenticated encryption under the shared secret. Stable client ID, service
   ID, change ID and old token fingerprint must be tied for exchange.
5. The service decrypts and checks the public key. Before taking over, the ownership of the new
   private key must also be proven, for example with a new signed challenge. The encryption of
   the public key alone does not prove this ownership.
6. Immediately before committing, the service checks the validity and blocking status of the old
   token and the unchanged identity assignment. The new key is atomically assigned to the same
   stable client ID; the old key is replaced. Property and existing ACL remain in place. The
   change does not extend rights.
7. The service confirms the commit. The client checks the new login and discards the old key
   only after the success has been clearly established. Shared Secret and pending change state
   are discarded after success, cancellation or deadline.

Withdrawal of rights, token revocation and expiration take precedence over a change that has not
yet been completed. At the start of rotation, the owner sets the replacement expiry to the earlier
of the old credential's `valid_until` and the current time plus `rotation.key_validity_seconds`.
Repeated rotations preserve or shorten that original window. To extend access, an administrator
can register a key with a later expiry for the same stable identity and revoke the superseded key.
Pending authentication challenges for a replaced or revoked key become invalid.

<a id="fristende-und-neustart-des-vorgangs"></a>

## End date and restart of the process

The transaction deadline is the earlier of the start time plus
`rotation.timeout_seconds` and the replacement key's expiry. At the deadline
the owner discards the pending exchange. If the current credential still
authenticates, a late commit receives a correlated `rotation_invalid` error.
The current key and security journal sequence remain unchanged. A retry uses
a new transaction ID and shared secret and counts against the same per-client
rotation rate limit.

Before the atomic commit, the previous key remains relevant. After a successful commit, the new
key is relevant even if the response was lost. A deadline does not roll back a previously
accepted key. The client therefore retains the new private key and can attempt to log on. If an
incomplete expiry fails, it restarts with the still valid accepted key; if none is valid or
exists, a new setup is necessary. No automatic reversion to a revoked or expired key is allowed.

On restart, the service restores the synchronized security journal. With `security_storage.sync: true`, `rotation_complete` confirms that the new key was synchronized. Durable confirmation is the default. Explicit `security_storage.sync: false` can lose unsynced changes on a crash. A lost commit response or failed synchronization leaves the outcome unknown; retain both keys and reconcile without automatically replaying the commit.

Withdrawal of rights, revocation and expiration take precedence over a still open commit. The
check and the commit are serialized against the current configuration generation. A limit does
not protect against every distributed attack; additional Listener-/Quellenlimits already apply
to successful authentication.

## Post-quantum migration

Rotation may replace Ed25519 with ML-DSA-65 while retaining the stable
identity. The AES-256-GCM field carries either the 32-byte Ed25519 or
1952-byte ML-DSA-65 raw public key, followed by its 16-byte authentication
tag before Base64 encoding. The proof uses the replacement key's algorithm.
ML-DSA-65 to Ed25519 rotation is rejected. Strict owners require existing
ML-DSA-65 credentials for login, so migrate classical clients before
enabling the strict profile. [Migration commands](security.md#post-quantum-target-for-v100)

<a id="umsetzung-des-lokalen-prototyps"></a>

## Protocol and CLI

`rotation_start` returns the transaction deadline and replacement expiry. The client
creates the shared secret and sends it with `rotation_confirm`. The owner sends back a
nonce and proof challenge. The client submits the encrypted public key and signed proof
in `rotation_commit`. The owner applies the replacement atomically under its core lock.

Run `mynofy rotate` to initiate the exchange manually. The CLI writes the new private key
to a separate file before the commit and refuses to overwrite an existing file. The owner
zeroizes the pending shared secret when it discards the transaction.

A public key is not a secret. The additional shared secret can tie the change to an agreed
process, but does not protect a key exchange without the already authenticated TLS channel. The
permission to change comes from the valid old identity and the confirmation, not just from the
knowledge of a secret brought by the client itself.
