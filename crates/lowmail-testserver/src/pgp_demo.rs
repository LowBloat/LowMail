//! OpenPGP demo material: Alice's demo key and messages from Bob signed
//! and encrypted with his, for the demo mailbox and the tests. Made once by
//! `cargo test -p lowmail-core --test pgp_demo -- --ignored make_demo_material`
//! (the test server itself has no OpenPGP code).
//!
//! These keys are public test fixtures: never use them for real mail.

/// The passphrase of the demo keys (documented, for the demo only).
pub const PASSPHRASE: &str = "lowmail-demo";

/// Alice's secret key (Ed25519/Cv25519), locked with [`PASSPHRASE`].
pub const ALICE_SECRET_KEY: &str = include_str!("pgp_demo/alice.sec.asc");

/// Bob's public key.
pub const BOB_PUBLIC_KEY: &str = include_str!("pgp_demo/bob.pub.asc");

/// Bob's `Autocrypt` header field (with its line break).
pub(crate) const BOB_AUTOCRYPT: &str = include_str!("pgp_demo/bob.autocrypt.txt");

/// PGP/MIME encrypted to Alice and Bob, signed by Bob: text and a CSV.
pub(crate) const ENCRYPTED: &str = include_str!("pgp_demo/encrypted.eml");

/// PGP/MIME signed by Bob.
pub(crate) const SIGNED: &str = include_str!("pgp_demo/signed.eml");

/// [`SIGNED`] with its text changed after signing.
pub(crate) const TAMPERED: &str = include_str!("pgp_demo/tampered.eml");

/// An inline encrypted and signed block (older clients).
pub(crate) const INLINE: &str = include_str!("pgp_demo/inline.asc");
