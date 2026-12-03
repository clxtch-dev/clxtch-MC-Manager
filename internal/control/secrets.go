// Copyright (c) 2026 clxtch.dev
package control

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/clxtch-dev/clxtch-MC-Manager/internal/model"
	"github.com/jackc/pgx/v5"
)

func gcm(key []byte) (cipher.AEAD, error) {
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	return cipher.NewGCM(block)
}
func randomBytes(n int) []byte                     { data := make([]byte, n); rand.Read(data); return data }
func bindSecret(id, server, purpose string) []byte { return []byte(id + "|" + server + "|" + purpose) }

type sealed struct{ Wrapped, Nonce, Data []byte }

func (s *Control) seal(id, server, purpose, plaintext string) (sealed, error) {
	if len(s.SecretKey) != 32 {
		return sealed{}, errors.New("secret encryption is unavailable")
	}
	key := randomBytes(32)
	wrapper, e := gcm(s.SecretKey)
	if e != nil {
		return sealed{}, e
	}
	algorithm, e := gcm(key)
	if e != nil {
		return sealed{}, e
	}
	aad := bindSecret(id, server, purpose)
	nonce := randomBytes(wrapper.NonceSize())
	envelope := wrapper.Seal(nonce, nonce, key, aad)
	nonce = randomBytes(algorithm.NonceSize())
	return sealed{envelope, nonce, algorithm.Seal(nil, nonce, []byte(plaintext), aad)}, nil
}
func (s *Control) openSecret(id, server, purpose string, enc sealed) (string, error) {
	if len(s.SecretKey) != 32 {
		return "", errors.New("secret encryption is unavailable")
	}
	wrapper, e := gcm(s.SecretKey)
	if e != nil {
		return "", e
	}
	if len(enc.Wrapped) < wrapper.NonceSize() || len(enc.Nonce) != wrapper.NonceSize() {
		return "", errors.New("invalid encrypted secret")
	}
	aad := bindSecret(id, server, purpose)
	n := wrapper.NonceSize()
	key, e := wrapper.Open(nil, enc.Wrapped[:n], enc.Wrapped[n:], aad)
	if e != nil {
		return "", e
	}
	algorithm, e := gcm(key)
	if e != nil {
		return "", e
	}
	b, e := algorithm.Open(nil, enc.Nonce, enc.Data, aad)
	return string(b), e
}
func (s *Control) curseKey(ctx context.Context) (string, error) {
	var id string
	var data sealed
	e := s.Store.DB.QueryRow(ctx, `SELECT id::text,wrapped_key,nonce,ciphertext FROM clxtch.secrets WHERE purpose='curseforge' AND server_id IS NULL`).
		Scan(&id, &data.Wrapped, &data.Nonce, &data.Data)
	if e != nil {
		return "", e
	}
	return s.openSecret(id, "", "curseforge", data)
}
func (s *Control) changeCurseKey(w http.ResponseWriter, r *http.Request) {
	var in struct{ APIKey string }
	if r.Method != "DELETE" {
		if !readJSON(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.APIKey) != in.APIKey || len(in.APIKey) < 1 || len(in.APIKey) > 512 || strings.ContainsAny(in.APIKey, "\x00\r\n") {
			problem(w, r, 422, "VALIDATION_FAILED", "Invalid CurseForge API key.")
			return
		}
	}
	ctx := r.Context()
	p := who(r)
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `DELETE FROM clxtch.secrets WHERE purpose='curseforge' AND server_id IS NULL`); e != nil {
		s.fail(w, r, e)
		return
	}
	if r.Method != "DELETE" {
		id := model.ID()
		data, e := s.seal(id, "", "curseforge", in.APIKey)
		if e != nil {
			s.fail(w, r, e)
			return
		}
		if _, e = tx.Exec(ctx, `INSERT INTO clxtch.secrets(id,purpose,key_id,wrapped_key,nonce,ciphertext) VALUES($1,'curseforge','v1',$2,$3,$4)`,
			id, data.Wrapped, data.Nonce, data.Data); e != nil {
			s.fail(w, r, e)
			return
		}
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,action,outcome) VALUES($1,'provider.curseforge','succeeded')`, p.ID); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	w.WriteHeader(204)
}

var webhookPath = regexp.MustCompile(`^/api/webhooks/[0-9]{1,30}/[A-Za-z0-9._-]{20,256}$`)
var eventNames = []string{"server.crashed", "update.committed", "update.rolled_back", "update.restore_failed", "backup.failed"}

func discordURL(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Scheme == "https" && u.Host == "discord.com" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.RawPath == "" && webhookPath.MatchString(u.Path)
}
func (s *Control) webhooks(w http.ResponseWriter, r *http.Request) {
	s.listJSON(w, r, `SELECT id::text,jsonb_build_object('id',id,'events',events,'enabled',enabled) FROM clxtch.webhooks
 WHERE server_id=$3 AND id::text>$1 ORDER BY id::text LIMIT $2`, "", r.PathValue("serverId"))
}
func (s *Control) createWebhook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL     string
		Events  []string
		Enabled bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !discordURL(in.URL) || len(in.Events) == 0 || len(in.Events) > len(eventNames) {
		problem(w, r, 422, "VALIDATION_FAILED", "Provide a Discord webhook and at least one supported event.")
		return
	}
	slices.Sort(in.Events)
	in.Events = slices.Compact(in.Events)
	for _, event := range in.Events {
		if !slices.Contains(eventNames, event) {
			problem(w, r, 422, "VALIDATION_FAILED", "Unsupported webhook event.")
			return
		}
	}
	p := who(r)
	server := r.PathValue("serverId")
	secretID, hook := model.ID(), model.ID()
	secret, e := s.seal(secretID, server, "discord", in.URL)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.secrets(id,server_id,purpose,key_id,wrapped_key,nonce,ciphertext)
 VALUES($1,$2,'discord','v1',$3,$4,$5)`, secretID, server, secret.Wrapped, secret.Nonce, secret.Data); e != nil {
		s.fail(w, r, e)
		return
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.webhooks(id,server_id,secret_id,events,enabled) VALUES($1,$2,$3,$4,$5)`,
		hook, server, secretID, in.Events, in.Enabled); e != nil {
		s.fail(w, r, e)
		return
	}
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'webhooks.create','succeeded')`, p.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	jsonResponse(w, 201, map[string]any{"id": hook, "events": in.Events, "enabled": in.Enabled})
}
func (s *Control) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, server := r.PathValue("webhookId"), r.PathValue("serverId")
	if !uuid.MatchString(id) {
		s.fail(w, r, pgx.ErrNoRows)
		return
	}
	ctx := r.Context()
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `DELETE FROM clxtch.webhook_deliveries WHERE webhook_id IN (SELECT id FROM clxtch.webhooks WHERE server_id=$1 AND id=$2)`, server, id); e != nil {
		s.fail(w, r, e)
		return
	}
	var secret string
	e = tx.QueryRow(ctx, `DELETE FROM clxtch.webhooks WHERE server_id=$1 AND id=$2 RETURNING secret_id::text`, server, id).Scan(&secret)
	if e != nil {
		s.fail(w, r, e)
		return
	}
	if _, e = tx.Exec(ctx, `DELETE FROM clxtch.secrets WHERE id=$1`, secret); e != nil {
		s.fail(w, r, e)
		return
	}
	p := who(r)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.audit_events(actor_id,server_id,action,outcome) VALUES($1,$2,'webhooks.delete','succeeded')`, p.ID, server); e != nil {
		s.fail(w, r, e)
		return
	}
	if e = tx.Commit(ctx); e != nil {
		s.fail(w, r, e)
		return
	}
	w.WriteHeader(204)
}
func (s *Control) runWebhooks(ctx context.Context) {
	if len(s.SecretKey) != 32 {
		return
	}
	client := *s.Catalog
	client.Timeout = 10 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for range 10 {
				if e := s.deliver(ctx, &client); e != nil {
					break
				}
			}
		}
	}
}
func (s *Control) deliver(ctx context.Context, client *http.Client) error {
	tx, e := s.Store.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `INSERT INTO clxtch.webhook_deliveries(webhook_id,event_id)
 SELECT h.id,o.id FROM clxtch.outbox o JOIN clxtch.webhooks h ON h.server_id=o.server_id AND o.event_type=ANY(h.events)
 WHERE h.enabled AND o.created_at>now()-interval '1 day'
 AND NOT EXISTS(SELECT 1 FROM clxtch.webhook_deliveries d WHERE d.webhook_id=h.id AND d.event_id=o.id)
 ORDER BY o.created_at LIMIT 50 ON CONFLICT DO NOTHING`); e != nil {
		return e
	}
	var hook, event, server, kind, secret string
	var data sealed
	var attempts int
	e = tx.QueryRow(ctx, `SELECT d.webhook_id::text,d.event_id::text,h.server_id::text,o.event_type,k.id::text,
 k.wrapped_key,k.nonce,k.ciphertext,d.attempts+1 FROM clxtch.webhook_deliveries d
 JOIN clxtch.webhooks h ON h.id=d.webhook_id JOIN clxtch.outbox o ON o.id=d.event_id JOIN clxtch.secrets k ON k.id=h.secret_id
 WHERE h.enabled AND d.state IN('queued','running') AND d.next_attempt_at<=now()
 ORDER BY d.next_attempt_at LIMIT 1 FOR UPDATE OF d SKIP LOCKED`).
		Scan(&hook, &event, &server, &kind, &secret, &data.Wrapped, &data.Nonce, &data.Data, &attempts)
	if errors.Is(e, pgx.ErrNoRows) {
		if commit := tx.Commit(ctx); commit != nil {
			return commit
		}
		return e
	}
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE clxtch.webhook_deliveries SET state='running',attempts=$3,next_attempt_at=now()+interval '1 minute'
 WHERE webhook_id=$1 AND event_id=$2`, hook, event, attempts); e != nil {
		return e
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	outcome := "failed"
	var status *int
	delay := time.Duration(min(3600, 15*(1<<min(attempts, 8)))) * time.Second
	endpoint, e := s.openSecret(secret, server, "discord", data)
	if e == nil && discordURL(endpoint) {
		message, _ := json.Marshal(map[string]any{"content": fmt.Sprintf("clxtch MC-Manager · %s\nServer %s · Event %s", kind, server, event),
			"allowed_mentions": map[string]any{"parse": []string{}}})
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(message))
		if e == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "clxtch-MC-Manager (https://clxtch.dev)")
			result, e := client.Do(req)
			if e != nil {
				if attempts < 8 {
					outcome = "queued"
				}
			} else {
				result.Body.Close()
				status = &result.StatusCode
				if result.StatusCode >= 200 && result.StatusCode <= 299 {
					outcome = "succeeded"
				} else if attempts < 8 && (result.StatusCode == 429 || result.StatusCode >= 500) {
					outcome = "queued"
					if retry, e := strconv.ParseFloat(result.Header.Get("Retry-After"), 64); e == nil && retry > 0 && retry < 86400 {
						delay = max(delay, time.Duration(retry*float64(time.Second)))
					}
				}
			}
		}
	}
	_, e = s.Store.DB.Exec(ctx, `UPDATE clxtch.webhook_deliveries SET state=$4,last_status=$5,next_attempt_at=now()+$6*interval '1 second'
 WHERE webhook_id=$1 AND event_id=$2 AND attempts=$3`, hook, event, attempts, outcome, status, delay.Seconds())
	return e
}
