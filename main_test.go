package main

import (
	"encoding/base64"
	"encoding/json"
	"io/ioutil"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alash3al/go-smtpsrv"
)

func TestParseHeaders(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string]string
	}{
		{"empty", "", map[string]string{}},
		{"single", "X-Token:abc", map[string]string{"X-Token": "abc"}},
		{"multiple with whitespace", " A : 1 , B:2", map[string]string{"A": "1", "B": "2"}},
		{"value containing colon", "Authorization:Basic dXNlcjpwYXNz:x", map[string]string{"Authorization": "Basic dXNlcjpwYXNz:x"}},
		{"url value", "X-Callback:http://example.com:8080/a", map[string]string{"X-Callback": "http://example.com:8080/a"}},
		{"skips malformed and empty", "bogus,,A:1,", map[string]string{"A": "1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseHeaders(tt.raw); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseHeaders(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestAllowedDomain(t *testing.T) {
	tests := []struct {
		addr, domain string
		want         bool
	}{
		{"a@example.com", "", true},
		{"a@example.com", "example.com", true},
		{"a@other.com", "example.com", false},
		{"a@sub.example.com", "example.com", false},
		{"no-at-sign", "example.com", false},
	}
	for _, tt := range tests {
		if got := allowedDomain(tt.addr, tt.domain); got != tt.want {
			t.Errorf("allowedDomain(%q, %q) = %v, want %v", tt.addr, tt.domain, got, tt.want)
		}
	}
}

type webhookRequest struct {
	header http.Header
	body   EmailMessage
}

var (
	smtpAddr     string
	smtpOnce     sync.Once
	webhookMu    sync.Mutex
	webhookCalls []webhookRequest
	webhookCode  = http.StatusOK
)

// startServers starts a fake webhook and the SMTP server once for all end-to-end tests.
func startServers(t *testing.T) {
	smtpOnce.Do(func() {
		hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			data, _ := ioutil.ReadAll(r.Body)
			var msg EmailMessage
			if err := json.Unmarshal(data, &msg); err != nil {
				t.Errorf("webhook received invalid JSON: %v", err)
			}
			webhookMu.Lock()
			defer webhookMu.Unlock()
			webhookCalls = append(webhookCalls, webhookRequest{r.Header, msg})
			w.WriteHeader(webhookCode)
		}))
		*flagWebhook = hook.URL

		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		smtpAddr = l.Addr().String()
		l.Close()

		cfg := serverConfig()
		cfg.ListenAddr = smtpAddr
		go smtpsrv.ListenAndServe(cfg)

		for i := 0; i < 50; i++ {
			if c, err := net.Dial("tcp", smtpAddr); err == nil {
				c.Close()
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("smtp server did not start")
	})
}

// setup resets webhook state and global flags, restoring them after the test.
func setup(t *testing.T, domain, hdrs string, code int) {
	startServers(t)
	oldDomain, oldHeaders := *flagDomain, *headers
	*flagDomain, *headers = domain, hdrs
	webhookMu.Lock()
	webhookCalls, webhookCode = nil, code
	webhookMu.Unlock()
	t.Cleanup(func() {
		*flagDomain, *headers = oldDomain, oldHeaders
	})
}

func send(to, msg string) error {
	return smtp.SendMail(smtpAddr, nil, "sender@example.com", []string{to}, []byte(strings.ReplaceAll(msg, "\n", "\r\n")))
}

func calls() []webhookRequest {
	webhookMu.Lock()
	defer webhookMu.Unlock()
	return append([]webhookRequest(nil), webhookCalls...)
}

func TestDeliversToWebhook(t *testing.T) {
	setup(t, "", "X-Token:abc,Authorization:Basic a:b", http.StatusOK)

	err := send("rcpt@example.com", `From: Sender <sender@example.com>
To: Rcpt <rcpt@example.com>
Cc: cc@example.com
Subject: Hello
Message-ID: <id-1@example.com>
MIME-Version: 1.0
Content-Type: text/plain; charset=utf-8

Hello world
`)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(got))
	}
	req := got[0]
	if v := req.header.Get("X-Token"); v != "abc" {
		t.Errorf("X-Token = %q, want abc", v)
	}
	if v := req.header.Get("Authorization"); v != "Basic a:b" {
		t.Errorf("Authorization = %q, want %q", v, "Basic a:b")
	}
	if v := req.header.Get("Content-Type"); v != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", v)
	}
	m := req.body
	if m.Subject != "Hello" {
		t.Errorf("Subject = %q, want Hello", m.Subject)
	}
	if m.ID != "id-1@example.com" {
		t.Errorf("ID = %q, want id-1@example.com", m.ID)
	}
	if strings.TrimSpace(m.Body.Text) != "Hello world" {
		t.Errorf("Body.Text = %q, want Hello world", m.Body.Text)
	}
	if m.Addresses.From == nil || m.Addresses.From.Address != "sender@example.com" {
		t.Errorf("From = %+v, want sender@example.com", m.Addresses.From)
	}
	if m.Addresses.To == nil || m.Addresses.To.Address != "rcpt@example.com" {
		t.Errorf("To = %+v, want rcpt@example.com", m.Addresses.To)
	}
	if len(m.Addresses.Cc) != 1 || m.Addresses.Cc[0].Address != "cc@example.com" {
		t.Errorf("Cc = %+v, want [cc@example.com]", m.Addresses.Cc)
	}
}

func TestDeliversAttachment(t *testing.T) {
	setup(t, "", "", http.StatusOK)

	err := send("rcpt@example.com", `From: sender@example.com
To: rcpt@example.com
Subject: Attachment
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="BOUNDARY"

--BOUNDARY
Content-Type: text/plain; charset=utf-8

See attached
--BOUNDARY
Content-Type: application/octet-stream
Content-Disposition: attachment; filename="note.txt"
Content-Transfer-Encoding: base64

`+base64.StdEncoding.EncodeToString([]byte("file contents"))+`
--BOUNDARY--
`)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	got := calls()
	if len(got) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(got))
	}
	a := got[0].body.Attachments
	if len(a) != 1 {
		t.Fatalf("attachments = %d, want 1", len(a))
	}
	if a[0].Filename != "note.txt" || a[0].ContentType != "application/octet-stream" {
		t.Errorf("attachment = %q (%q), want note.txt (application/octet-stream)", a[0].Filename, a[0].ContentType)
	}
	if text := strings.TrimSpace(got[0].body.Body.Text); text != "See attached" {
		t.Errorf("Body.Text = %q, want See attached", text)
	}
	if data, _ := base64.StdEncoding.DecodeString(a[0].Data); string(data) != "file contents" {
		t.Errorf("Data = %q, want file contents", data)
	}
}

func TestRejectsUnauthorizedDomain(t *testing.T) {
	setup(t, "example.com", "", http.StatusOK)

	if err := send("rcpt@other.com", "Subject: x\n\nbody\n"); err == nil {
		t.Fatal("expected rejection for unauthorized domain")
	}
	if n := len(calls()); n != 0 {
		t.Errorf("webhook calls = %d, want 0", n)
	}

	if err := send("rcpt@example.com", "Subject: x\n\nbody\n"); err != nil {
		t.Fatalf("send to allowed domain: %v", err)
	}
	if n := len(calls()); n != 1 {
		t.Errorf("webhook calls = %d, want 1", n)
	}
}

func TestRejectsOnWebhookError(t *testing.T) {
	setup(t, "", "", http.StatusInternalServerError)

	err := send("rcpt@example.com", "Subject: x\n\nbody\n")
	if err == nil || !strings.Contains(err.Error(), "E2") {
		t.Fatalf("err = %v, want E2 error", err)
	}
}
