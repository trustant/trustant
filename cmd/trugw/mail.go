// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

// mail.go sends mail through Fastmail's JMAP API: an API token does not work
// for SMTP.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"time"
)

type Mail struct {
	To, Subject, Text, HTML string
}

type Mailer interface {
	Send(ctx context.Context, m Mail) error
}

const (
	fastmailSession = "https://api.fastmail.com/jmap/session"
	jmapCore        = "urn:ietf:params:jmap:core"
	jmapMail        = "urn:ietf:params:jmap:mail"
	jmapSubmission  = "urn:ietf:params:jmap:submission"
)

type fastmail struct {
	token, from string
	sessionURL  string
	client      *http.Client
}

func newFastmail(token, from, sessionURL string) *fastmail {
	return &fastmail{token: token, from: from, sessionURL: sessionURL, client: &http.Client{Timeout: 30 * time.Second}}
}

func (f *fastmail) do(ctx context.Context, method, url string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fastmail: HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

// call runs JMAP method calls and returns the arguments of each answer.
func (f *fastmail) call(ctx context.Context, api string, calls ...[]any) ([]json.RawMessage, error) {
	var resp struct {
		MethodResponses [][]json.RawMessage `json:"methodResponses"`
	}
	err := f.do(ctx, http.MethodPost, api, obj{"using": []string{jmapCore, jmapMail, jmapSubmission}, "methodCalls": calls}, &resp)
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	for _, r := range resp.MethodResponses {
		var name string
		if len(r) < 2 || json.Unmarshal(r[0], &name) != nil {
			return nil, errors.New("fastmail: malformed answer")
		}
		if name == "error" {
			return nil, fmt.Errorf("fastmail: %s", r[1])
		}
		out = append(out, r[1])
	}
	if len(out) < len(calls) {
		return nil, errors.New("fastmail: missing answers")
	}
	return out, nil
}

type jmapTarget struct{ api, mailAccount, submitAccount, drafts, identity string }

// lookup finds the account, the Drafts mailbox and the sender's identity.
func (f *fastmail) lookup(ctx context.Context) (t jmapTarget, err error) {
	var session struct {
		APIURL          string            `json:"apiUrl"`
		PrimaryAccounts map[string]string `json:"primaryAccounts"`
	}
	if err = f.do(ctx, http.MethodGet, f.sessionURL, nil, &session); err != nil {
		return t, err
	}
	t.api, t.mailAccount, t.submitAccount = session.APIURL, session.PrimaryAccounts[jmapMail], session.PrimaryAccounts[jmapSubmission]
	if t.api == "" || t.mailAccount == "" || t.submitAccount == "" {
		return t, errors.New("fastmail: the token needs the Email and Email submission permissions")
	}
	answers, err := f.call(ctx, t.api,
		[]any{"Mailbox/query", obj{"accountId": t.mailAccount, "filter": obj{"role": "drafts"}}, "0"},
		[]any{"Identity/get", obj{"accountId": t.submitAccount}, "1"})
	if err != nil {
		return t, err
	}
	var boxes struct{ IDs []string }
	var identities struct{ List []struct{ ID, Email string } }
	if json.Unmarshal(answers[0], &boxes) != nil || json.Unmarshal(answers[1], &identities) != nil || len(boxes.IDs) == 0 {
		return t, errors.New("fastmail: no Drafts mailbox")
	}
	t.drafts = boxes.IDs[0]
	_, domain, _ := strings.Cut(f.from, "@")
	for _, i := range identities.List {
		if strings.EqualFold(i.Email, f.from) {
			t.identity = i.ID
			return t, nil
		}
		if strings.EqualFold(i.Email, "*@"+domain) {
			t.identity = i.ID
		}
	}
	if t.identity == "" {
		return t, fmt.Errorf("fastmail: %s is not an identity of this account", f.from)
	}
	return t, nil
}

func (f *fastmail) Send(ctx context.Context, m Mail) error {
	t, err := f.lookup(ctx)
	if err != nil {
		return err
	}
	email := obj{
		"mailboxIds": obj{t.drafts: true}, "keywords": obj{"$draft": true, "$seen": true},
		"from": []obj{{"name": "Trustant", "email": f.from}}, "to": []obj{{"email": m.To}}, "subject": m.Subject,
		"bodyValues": obj{"t": obj{"value": m.Text}, "h": obj{"value": m.HTML}},
		"textBody":   []obj{{"partId": "t", "type": "text/plain"}}, "htmlBody": []obj{{"partId": "h", "type": "text/html"}},
	}
	// The message is destroyed once sent: it holds a code.
	answers, err := f.call(ctx, t.api,
		[]any{"Email/set", obj{"accountId": t.mailAccount, "create": obj{"m": email}}, "0"},
		[]any{"EmailSubmission/set", obj{"accountId": t.submitAccount,
			"create":                obj{"s": obj{"emailId": "#m", "identityId": t.identity}},
			"onSuccessDestroyEmail": []string{"#s"}}, "1"})
	if err != nil {
		return err
	}
	for _, a := range answers[:2] {
		var r struct {
			Created    map[string]json.RawMessage
			NotCreated map[string]struct{ Type, Description string }
		}
		if err := json.Unmarshal(a, &r); err != nil {
			return err
		}
		for _, e := range r.NotCreated {
			return fmt.Errorf("fastmail: not sent: %s %s", e.Type, e.Description)
		}
		if len(r.Created) == 0 {
			return errors.New("fastmail: not sent")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Messages
// ---------------------------------------------------------------------------

const whenFormat = "2 January 2006 at 15:04 UTC"

// keepApp is also in pages/terms.html and in the Deploy bar (main/mcpview-workbench.html).
const (
	testWarning = "This account is for testing only, and must not be used for illegal purposes."
	freeDays    = "Your app is kept free of charge for 7 days"
	buyKit      = "Buy the Developer Kit subscription"
	keepApp     = "Buy it with this same email: your app is kept, and stays published, as long as your subscription is active."
)

// codeMail has the code of a sign-in, and what to do next.
func codeMail(cfg Config, email, code string) Mail {
	terms := cfg.BaseURL + "/terms"
	text := "Your Trustant activation code is: " + code + "\n\n" +
		"1. Enter the code in the page where you connect Trustant. It is valid for 15 minutes.\n\n" +
		"2. When your app is ready, confirm: you go back to Claude.\n\n" +
		"3. In a new chat, ask: Show Trustant app\n\n" +
		"4. Then build what you want.\n\n" +
		freeDays + ".\n\n" + buyKit + " (€99/year) to keep the app and additionally get to:\n- Build multiple apps on your machine\n- Use local AI to build apps\n- Package your apps to publish them on your own servers\n" + devKitURL + "\n" + keepApp + "\n\n" +
		"--\n" + testWarning + "\nTerms of use: " + terms + "\n" +
		noRequest + "\n\nTrustant by Nuvolaris\n"
	return Mail{To: email, Subject: code + " is your Trustant activation code", Text: text, HTML: codeHTML(code, terms)}
}

const noRequest = "If you did not ask for this code, ignore this email, and never give the code to anybody."

// codeHTML has the look of the mails of the website (cloudflare/shop/mail.js
// there): mail clients drop <style>, so one 600 px table with inline styles.
func codeHTML(code, terms string) string {
	const (
		orange = "#f26a21"
		ink    = "#1f2328"
		muted  = "#6b7178"
	)
	step := func(n, text string) string {
		return `<tr><td valign="top" style="padding:0 12px 8px 0;color:` + orange + `;font-weight:700;">` + n + `</td><td style="padding:0 0 8px;">` + text + `</td></tr>`
	}
	box := func(inner string) string {
		return `<tr><td style="padding:0 40px 32px;"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#fbf7f4;border:1px solid #efe6df;border-radius:12px;">` +
			`<tr><td style="padding:18px 20px;font-size:14px;line-height:1.6;color:` + ink + `;">` + inner + `</td></tr></table></td></tr>`
	}
	e := html.EscapeString
	return `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Your Trustant activation code</title></head>
<body style="margin:0;padding:0;background:#f3efeb;">
<div style="display:none;max-height:0;overflow:hidden;">Enter the code to connect Trustant to Claude.</div>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f3efeb;">
<tr><td align="center" style="padding:32px 12px;">
  <table role="presentation" width="600" cellpadding="0" cellspacing="0" style="width:100%;max-width:600px;background:#ffffff;border-radius:16px;overflow:hidden;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;">
    <tr><td align="center" style="background:#17120f;padding:32px 24px;">
      <img src="https://trustant.ai/img/logo-trustant-ai-white.png" width="240" alt="Trustant" style="display:block;border:0;width:240px;height:auto;color:#ffffff;">
    </td></tr>
    <tr><td style="height:4px;background:` + orange + `;font-size:0;line-height:0;">&nbsp;</td></tr>
    <tr><td style="padding:40px 40px 8px;color:` + ink + `;">
      <p style="margin:0 0 16px;font-size:16px;">Hello,</p>
      <h1 style="margin:0 0 16px;font-size:26px;line-height:1.25;font-weight:700;">Your activation code</h1>
      <p style="margin:0 0 28px;font-size:16px;line-height:1.6;color:` + muted + `;">Enter it in the page where you connect Trustant. It is valid for 15 minutes.</p>
    </td></tr>
    <tr><td align="center" style="padding:0 40px 32px;">
      <div style="display:inline-block;background:#fbf7f4;border:2px solid ` + orange + `;border-radius:12px;padding:14px 20px 14px 32px;font-family:'SFMono-Regular',Menlo,Consolas,monospace;font-size:36px;font-weight:700;letter-spacing:12px;color:` + ink + `;">` + e(code) + `</div>
    </td></tr>
    ` + box(`<table role="presentation" cellpadding="0" cellspacing="0" style="font-size:16px;line-height:1.6;color:`+ink+`;">`+
		step("1", "Enter the code")+
		step("2", "When your app is ready, confirm: you go back to Claude")+
		step("3", "In a new chat, ask: <strong>Show Trustant app</strong>")+
		step("4", "Then build what you want")+`</table>`) + `
    ` + box(`<strong style="font-size:18px;">`+freeDays+`</strong><p style="margin:8px 0 0;font-size:16px;line-height:1.6;"><a href="`+devKitURL+`" style="color:`+orange+`;font-weight:700;">`+buyKit+`</a> (€99/year) to keep the app and additionally get to:</p>`+
		`<ul style="margin:8px 0 0;padding-left:20px;font-size:16px;line-height:1.6;"><li>Build multiple apps on your machine</li><li>Use local AI to build apps</li><li>Package your apps to publish them on your own servers</li></ul><p style="margin:8px 0 0;">`+keepApp+`</p>`) + `
    <tr><td style="padding:0 40px 40px;font-size:14px;line-height:1.6;color:` + muted + `;"><strong style="color:` + ink + `;">` + e(testWarning) + `</strong> <a href="` + e(terms) + `" style="color:` + orange + `;">Terms of use</a>.<br>` + noRequest + `</td></tr>
    <tr><td style="padding:20px 40px;border-top:1px solid #eeeeee;font-size:12px;line-height:1.6;color:` + muted + `;">
      Trustant by Nuvolaris &middot; <a href="https://trustant.ai" style="color:` + muted + `;">trustant.ai</a>
    </td></tr>
  </table>
</td></tr>
</table>
</body>
</html>`
}

func operatorMail(cfg Config, subject, text string) Mail {
	return Mail{To: cfg.MailNotify, Subject: subject, Text: text, HTML: `<pre style="font-family:sans-serif">` + html.EscapeString(text) + "</pre>"}
}

// registrationNotice tells the operator about a new account and how to remove
// it.
func registrationNotice(cfg Config, a Account) Mail {
	return operatorMail(cfg, "New Trustant registration: "+a.Name, fmt.Sprintf(
		"New registration on %s\n\nUser name: %s\nEmail: %s\nRegistered: %s\nStarter: %s\nApplication: %s\n\nTo remove it, on the server:\nsudo k3s kubectl -n %s delete whisksuser %s\n",
		cfg.Domain, a.Name, a.Email, a.Created.UTC().Format(whenFormat), a.starter(), cfg.appURL(a.Name), cfg.OpsNamespace, a.Name))
}

func fullNotice(cfg Config) Mail {
	return operatorMail(cfg, "Trustant is full: nobody can register", fmt.Sprintf(
		"%s has %d accounts, its maximum, and refuses new registrations.\n\nRemove some users, on the server:\nsudo k3s kubectl -n %s delete whisksuser <name>\n\nor raise MAX_ACCOUNTS in /etc/trustant/gateway.env and run util/setup-gateway.sh again.\n",
		cfg.Domain, cfg.MaxAccounts, cfg.OpsNamespace))
}
