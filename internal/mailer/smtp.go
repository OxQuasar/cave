// Package mailer delivers sign-in links to a configured SMTP relay.
package mailer

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

func New(addr, from, username, password string, requireTLS bool) (func(string, string, string) error, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" || !mailbox(from) || ((username == "") != (password == "")) || (username != "" && !requireTLS) {
		return nil, errors.New("invalid SMTP relay, sender, or credentials (auth requires STARTTLS)")
	}
	return func(to, subject, body string) error {
		if !mailbox(to) || strings.ContainsAny(subject, "\r\n\x00") {
			return errors.New("invalid SMTP message headers")
		}
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return err
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().UTC().Add(10 * time.Second)); err != nil {
			return err
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			return err
		}
		defer c.Close()
		if requireTLS {
			if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return err
			}
		}
		if username != "" {
			if err := c.Auth(smtp.PlainAuth("", username, password, host)); err != nil {
				return err
			}
		}
		if err := c.Mail(from); err != nil {
			return err
		}
		if err := c.Rcpt(to); err != nil {
			return err
		}
		w, err := c.Data()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s", from, to, mime.QEncoding.Encode("utf-8", subject), body)
		if err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		return c.Quit()
	}, nil
}

func mailbox(s string) bool {
	if s == "" || strings.ContainsAny(s, "\r\n\x00") {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}
