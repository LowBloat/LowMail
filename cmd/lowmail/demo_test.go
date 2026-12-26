//go:build demo

package main

import "testing"

func TestDemoPorts(t *testing.T) {
	c, err := demoMailConfig()
	if err != nil || c.IMAPPort != 1143 || c.SMTPPort != 1025 || c.SievePort != 4190 || c.DAVPort != 5232 || c.OAuth != nil || !c.SeedDemoData {
		t.Errorf("%+v, %v", c, err)
	}
	t.Setenv("LOWMAIL_DEMO_OAUTH", "1")
	t.Setenv("LOWMAIL_DEMO_OAUTH_PORT", "2000")
	t.Setenv("LOWMAIL_DEMO_IMAP_PORT", " 0 ")
	t.Setenv("LOWMAIL_DEMO_DAV_PORT", "2001")
	c, err = demoMailConfig()
	if err != nil || c.IMAPPort != 0 || c.SMTPPort != 1025 || c.DAVPort != 2001 || c.OAuth == nil || c.OAuth.Port != 2000 {
		t.Errorf("%+v, %v", c, err)
	}
	t.Setenv("LOWMAIL_DEMO_SMTP_PORT", "x")
	if _, err = demoMailConfig(); err == nil || err.Error() != "LOWMAIL_DEMO_SMTP_PORT is not a port number: x" {
		t.Error(err)
	}
}
