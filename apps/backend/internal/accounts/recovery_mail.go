package accounts

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

type mailJob struct {
	nickname, address, purpose, proof string
}

type recoveryMailer struct {
	address, host, from, username, password string
	local                                   bool
	jobs                                    chan mailJob
}

// ConfigureRecoveryMail enables optional transactional email. Local plaintext
// SMTP is restricted to the local sink. Production requires authenticated TLS.
func (s *Service) ConfigureRecoveryMail(ctx context.Context, address, from, username, password string) error {
	if address == "" && from == "" && username == "" && password == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(address)
	sender, senderErr := mail.ParseAddress(from)
	if err != nil || host == "" || port == "" || senderErr != nil || sender.Address != from ||
		strings.ContainsAny(from, "\r\n") || s.web == nil {
		return errors.New("invalid recovery SMTP configuration")
	}
	ip := net.ParseIP(host)
	localHost := host == "localhost" || (ip != nil && ip.IsLoopback()) || (s.registration && host == "mailpit")
	local := !s.production && localHost && username == "" && password == ""
	if !local && (username == "" || password == "") {
		return errors.New("recovery SMTP requires credentials outside the local mail sink")
	}
	m := &recoveryMailer{address: address, host: host, from: from, username: username, password: password,
		local: local, jobs: make(chan mailJob, 32)}
	s.mail = m
	go s.deliverRecoveryMail(ctx, m)
	return nil
}

func (m *recoveryMailer) enqueue(job mailJob) bool {
	select {
	case m.jobs <- job:
		return true
	default:
		slog.Warn("recovery mail queue is full")
		return false
	}
}

func (s *Service) deliverRecoveryMail(ctx context.Context, m *recoveryMailer) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-m.jobs:
			delivery, cancel := context.WithTimeout(ctx, 6*time.Second)
			var err error
			if job.nickname != "" {
				job, err = s.issueEmailRecovery(delivery, job.nickname)
			}
			if err == nil && job.address != "" {
				err = m.send(delivery, s.origin, job)
			}
			cancel()
			if err != nil {
				slog.Warn("recovery mail delivery failed")
			}
		}
	}
}

func (m *recoveryMailer) send(ctx context.Context, origin string, job mailJob) error {
	dialer := &net.Dialer{}
	var conn net.Conn
	var err error
	if m.local {
		conn, err = dialer.DialContext(ctx, "tcp", m.address)
	} else {
		secure := &tls.Dialer{NetDialer: dialer, Config: &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}}
		conn, err = secure.DialContext(ctx, "tcp", m.address)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	defer client.Close()
	if !m.local {
		if err := client.Auth(smtp.PlainAuth("", m.username, m.password, m.host)); err != nil {
			return err
		}
	}
	if err := client.Mail(m.from); err != nil {
		return err
	}
	if err := client.Rcpt(job.address); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	subject := "Recover your Moodle Theme Shop account"
	if job.purpose == "verify" {
		subject = "Verify your Moodle Theme Shop recovery email"
	}
	_, err = fmt.Fprintf(data, "From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n"+
		"Open this link to continue. It expires in 20 minutes.\r\n\r\n%s/account#%s=%s\r\n\r\n"+
		"If you did not request this, you can ignore this message.\r\n", m.from, job.address, subject, origin, job.purpose, job.proof)
	if err != nil {
		return err
	}
	return data.Close()
}
