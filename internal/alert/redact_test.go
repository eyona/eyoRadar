package alert

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A network failure must not carry the key into the journal: net/http puts
// the whole URL, query included, in its error.
func TestFailedSendKeepsTheKeyOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens: the request fails before any answer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fm := &FreeMobile{User: "123", Pass: "SECRETKEY", BaseURL: "http://" + addr + "/sendmsg", Client: &http.Client{}}
	err = fm.Send(ctx, "t", "m")
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Fatalf("free mobile error = %v", err)
	}
	sg := &Signal{URLs: []string{"http://user:SECRETPASS@" + addr + "/v2/send"}, Client: &http.Client{}}
	err = sg.post(ctx, sg.URLs[0], []byte("{}"))
	if err == nil || strings.Contains(err.Error(), "SECRETPASS") {
		t.Fatalf("signal error = %v", err)
	}
	if !strings.Contains(err.Error(), "connect") && !strings.Contains(err.Error(), "refused") {
		t.Errorf("the cause is lost: %v", err)
	}
}

// shoutrrr's errors may quote the request, token included: a webhook's path
// and query, telegram's /bot<TOKEN>/ path.
func TestShoutrrrErrorKeepsTheTokenOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	n, err := NewShoutrrr("generic://" + addr + "/hook/PATHSECRET99?token=QUERYSECRET99&disabletls=yes")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = n.Send(ctx, "t", "m")
	if err == nil || strings.Contains(err.Error(), "PATHSECRET99") || strings.Contains(err.Error(), "QUERYSECRET99") {
		t.Fatalf("error = %v", err)
	}
	s := &Shoutrrr{secrets: urlSecrets([]string{"telegram://123456789:AAFakeBotToken_xyz@telegram?chats=42"})}
	got := s.redact(fmt.Errorf(`Post "https://api.telegram.org/bot123456789:AAFakeBotToken_xyz/sendMessage": timeout`)).Error()
	if strings.Contains(got, "AAFakeBotToken_xyz") || strings.Contains(got, "123456789") {
		t.Errorf("telegram error = %s", got)
	}
}
