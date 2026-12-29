package notify

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/user/versaDeploy/internal/config"
)

// smtpServer accepts one message and returns what the client said.
func smtpServer(t *testing.T, greeting string) (int, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var all strings.Builder
		defer func() { got <- all.String() }()
		fmt.Fprintf(c, "%s\r\n", greeting)
		data := false
		for in := bufio.NewScanner(c); in.Scan(); {
			line := in.Text()
			all.WriteString(line + "\n")
			switch {
			case data && line != ".":
			case strings.HasPrefix(line, "EHLO"):
				fmt.Fprint(c, "250-test\r\n250 AUTH PLAIN\r\n")
			case line == "DATA":
				data = true
				fmt.Fprint(c, "354 go\r\n")
			case line == "QUIT":
				fmt.Fprint(c, "221 bye\r\n")
				return
			case strings.HasPrefix(line, "AUTH"):
				fmt.Fprint(c, "235 ok\r\n")
			default:
				data = false
				fmt.Fprint(c, "250 ok\r\n")
			}
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, got
}

func TestMail(t *testing.T) {
	port, got := smtpServer(t, "220 test")
	e := &config.EmailConfig{To: []string{"Ana <ana@example.com>", "ops@example.com"}, Host: "127.0.0.1", Port: port, User: "bot@example.com", Password: "secret"}
	if err := Mail(e, "🔴 [web1] Disco lleno\nBcc: x@evil.test"); err != nil {
		t.Fatal(err)
	}
	msg := <-got
	for _, want := range []string{"MAIL FROM:<bot@example.com>", "RCPT TO:<ana@example.com>", "RCPT TO:<ops@example.com>", "Subject: =?utf-8?q?", "\n\n=F0=9F=94=B4 [web1] Disco lleno\nBcc: x@evil.test"} {
		if !strings.Contains(msg, want) {
			t.Errorf("without %q:\n%s", want, msg)
		}
	}
	if head, _, _ := strings.Cut(msg, "\n\n"); strings.Contains(head, "Bcc:") {
		t.Error("the text reached the headers")
	}
}

func TestMailErrors(t *testing.T) {
	port, _ := smtpServer(t, "554 go away")
	if err := Mail(&config.EmailConfig{To: []string{"a@example.com"}, From: "b@example.com", Host: "127.0.0.1", Port: port}, "x"); err == nil {
		t.Error("a refused message must be an error")
	}
	for _, e := range []config.EmailConfig{{Host: "h"}, {Host: "h", To: []string{"a@b.c"}}, {To: []string{"a@b.c"}, From: "a@b.c"}, {Host: "h", To: []string{"a@b.c\r\nBcc: x@y.z"}, From: "a@b.c"}, {Host: "h", To: []string{"a@b.c"}, From: "a@b.c", Port: 70000}} {
		if e.Validate() == nil {
			t.Errorf("accepted %+v", e)
		}
	}
}
