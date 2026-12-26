// Package updater updates LowMail from GitHub Releases with the manifest
// (latest.json) and the signatures of the Tauri updater that LowMail used up
// to 0.3.0: those installs and today's read one manifest and trust one key.
//
// An Updater does what the interface's commands ask: say whether this copy can
// update itself (Policy), look for a release (Check), download its package and
// verify the minisign signature (Download), then install it and restart
// (Install).
package updater

// PublicKey verifies every update: base64 of a minisign public key file, the
// key the Tauri builds trusted (plugins.updater.pubkey). Changing it strands
// every install that trusts the old one.
const PublicKey = "dW50cnVzdGVkIGNvbW1lbnQ6IG1pbmlzaWduIHB1YmxpYyBrZXk6IDI1RjQ3RjEyMkI4MkM4NUQKUldSZHlJSXJFbi8wSlJURUw5ZHZNemUwSEdxbkdxb0JHNnd0Y0NOTzZmaU5hUm9RZ3NSY1N4eW4K"

// ManifestURL is the manifest every release publishes.
const ManifestURL = "https://github.com/LowBloat/LowMail/releases/latest/download/latest.json"
