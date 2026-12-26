package model

// Trust signals of a message, computed by the engine (package trust).
type Trust struct {
	// Auth is SPF/DKIM/DMARC as checked by the receiving server; nil when the
	// message carries no Authentication-Results that can be trusted.
	Auth *AuthSummary `json:"auth"`
	// Warnings are the reasons to doubt the sender, most serious first.
	Warnings []TrustWarning `json:"warnings"`
	// ReplyToDomain: replies would go to this domain, not the sender's.
	ReplyToDomain *string `json:"replyToDomain"`
	// LinkMismatches counts links whose text shows another site than the one
	// they open (marked with data-lm-link-host in the HTML).
	LinkMismatches uint32 `json:"linkMismatches"`
	// Trackers counts tracking pixels and images from known trackers; always
	// blocked.
	Trackers uint32 `json:"trackers"`
	// BlockedImages counts remote images not loaded (trackers included).
	BlockedImages uint32 `json:"blockedImages"`
}

// AuthSummary is what the receiving server says of the sender.
type AuthSummary struct {
	// Server is the authserv-id of the trusted header (the receiving
	// server); empty when the server writes none (Microsoft 365).
	Server  string      `json:"server"`
	Verdict AuthVerdict `json:"verdict"`
	SPF     *AuthCheck  `json:"spf"`
	DKIM    *AuthCheck  `json:"dkim"`
	DMARC   *AuthCheck  `json:"dmarc"`
}

// AuthVerdict sums the checks up.
type AuthVerdict string

const (
	// VerdictPass: DMARC passed, or SPF/DKIM passed for the From domain with
	// nothing failing; and no warning about the From address.
	VerdictPass AuthVerdict = "pass"
	// VerdictFail: DMARC failed, or SPF and DKIM both failed.
	VerdictFail AuthVerdict = "fail"
	// VerdictPartial: anything in between (no policy, a pass for another
	// domain, neutral or temporary results, a sender warning).
	VerdictPartial AuthVerdict = "partial"
)

// AuthCheck is the result of one method.
type AuthCheck struct {
	Result AuthResult `json:"result"`
	// Details are properties as reported (smtp.mailfrom=example.com,
	// header.d=example.com, reason=...), for the details view.
	Details []string `json:"details"`
}

// AuthResult is an RFC 8601 result value (hardfail is read as fail).
type AuthResult string

const (
	AuthPass      AuthResult = "pass"
	AuthFail      AuthResult = "fail"
	AuthSoftfail  AuthResult = "softfail"
	AuthNeutral   AuthResult = "neutral"
	AuthNone      AuthResult = "none"
	AuthTemperror AuthResult = "temperror"
	AuthPermerror AuthResult = "permerror"
	AuthPolicy    AuthResult = "policy"
)

// WarningKind is a reason to doubt the sender.
type WarningKind string

const (
	// WarnNotAuthenticated: DMARC failed, or neither SPF nor DKIM vouches
	// for the sender.
	WarnNotAuthenticated WarningKind = "notAuthenticated"
	// WarnDisplayNameAddress: the display name shows an e-mail address
	// (Shown) other than the sender's (Actual).
	WarnDisplayNameAddress WarningKind = "displayNameAddress"
	// WarnLookalike: the sender's Domain Imitates a domain the user knows.
	WarnLookalike WarningKind = "lookalike"
)

// TrustWarning is one of them; Kind says which other fields it uses.
type TrustWarning struct {
	Kind     WarningKind `json:"kind"`
	Shown    string      `json:"shown,omitempty"`
	Actual   string      `json:"actual,omitempty"`
	Domain   string      `json:"domain,omitempty"`
	Imitates string      `json:"imitates,omitempty"`
}
