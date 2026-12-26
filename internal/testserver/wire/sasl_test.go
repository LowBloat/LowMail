package wire

import "testing"

func TestDecodePlain(t *testing.T) {
	encoded := EncodeBase64([]byte("\x00alice@lowmail.test\x00alice"))
	if user, password, ok := DecodePlain([]byte(encoded[:8] + "\r\n " + encoded[8:])); !ok || user != "alice@lowmail.test" || password != "alice" {
		t.Errorf("got %q, %q, %t", user, password, ok)
	}
	for _, bad := range []string{
		"!!", "", "YQ", "YR==", // base64: other characters, nothing, no padding, bits left over
		EncodeBase64([]byte("alice\x00alice")), EncodeBase64([]byte("\x00a\x00b\x00c")), EncodeBase64([]byte("\x00a\x00\xff")),
	} {
		if user, password, ok := DecodePlain([]byte(bad)); ok {
			t.Errorf("%q: got %q, %q", bad, user, password)
		}
	}
}

func TestTokenMechanisms(t *testing.T) {
	for _, tt := range []struct {
		mechanism         TokenMechanism
		raw               string
		wantUser, wantTok string
	}{
		{XOAuth2, "user=alice@lowmail.test\x01auth=Bearer tok-1\x01\x01", "alice@lowmail.test", "tok-1"},
		{XOAuth2, "auth=bearer  t \x01user=\x01", "", "t"},
		{XOAuth2, "user=a\x01auth=Basic x\x01\x01", "", ""},
		{XOAuth2, "user=a\x01auth=Bearer \x01\x01", "", ""},
		{XOAuth2, "user=a\x01\x01", "", ""},
		{XOAuth2, "auth=Bearer t\x01\x01", "", ""},
		{XOAuth2, "user=\xff\x01auth=Bearer t\x01\x01", "", ""},
		{OAuthBearer, "n,a=a=2Cb@lowmail.test,\x01host=localhost\x01port=143\x01auth=Bearer tok-2\x01\x01", "a,b@lowmail.test", "tok-2"},
		{OAuthBearer, "y,a=a=3Db,\x01auth=Bearer t\x01\x01", "a=b", "t"},
		{OAuthBearer, "p=x,a=b,\x01auth=Bearer t\x01\x01", "", ""},
		{OAuthBearer, "n,,\x01auth=Bearer t\x01\x01", "", ""},
		{OAuthBearer, "n,a=b,\x01\x01", "", ""},
		{OAuthBearer, "n,a=b,", "", ""},
	} {
		user, token, ok := tt.mechanism.Decode([]byte(EncodeBase64([]byte(tt.raw))))
		if ok != (tt.wantTok != "") || ok && (user != tt.wantUser || token != tt.wantTok) {
			t.Errorf("%s %q: got %q, %q, %t", tt.mechanism, tt.raw, user, token, ok)
		}
	}
	if m, ok := ParseTokenMechanism("xoauth2"); !ok || m != XOAuth2 {
		t.Error("xoauth2")
	}
	if m, ok := ParseTokenMechanism("OAuthBearer"); !ok || m != OAuthBearer {
		t.Error("OAuthBearer")
	}
	if _, ok := ParseTokenMechanism("PLAIN"); ok {
		t.Error("PLAIN has no token")
	}
}
