// Package pgpdemo has OpenPGP material for the demo mailbox and the tests:
// Alice's key, and messages from Bob that are signed and encrypted with his.
// It was made once with LowMail's own OpenPGP code; the test server has none.
//
// These keys are public test fixtures: never use them for real mail.
package pgpdemo

import _ "embed"

// Passphrase unlocks the demo keys.
const Passphrase = "lowmail-demo"

// AliceSecretKey is Alice's key (Ed25519 and Cv25519), locked with
// Passphrase.
//
//go:embed alice.sec.asc
var AliceSecretKey string

// BobPublicKey is the public key of the sender of the demo messages.
//
//go:embed bob.pub.asc
var BobPublicKey string

// BobAutocrypt is Bob's Autocrypt header field, with its line break.
//
//go:embed bob.autocrypt.txt
var BobAutocrypt string

// Encrypted is PGP/MIME encrypted to Alice and Bob and signed by Bob: a text
// and a CSV file.
//
//go:embed encrypted.eml
var Encrypted string

// Signed is PGP/MIME signed by Bob.
//
//go:embed signed.eml
var Signed string

// Tampered is Signed with its text changed after signing.
//
//go:embed tampered.eml
var Tampered string

// Inline is an encrypted and signed block without MIME, as older programs
// send it.
//
//go:embed inline.asc
var Inline string
