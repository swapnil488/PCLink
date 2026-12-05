package main

// Internet relay: lets a paired phone reach this PC when they are on different
// networks. Both sides connect out to a public ntfy server (https://ntfy.sh by
// default); nothing needs to be opened on the router.
//
// Each paired phone gets two private topics derived from its secret token, one
// for requests to the PC and one for replies to the phone. Every message is
// encrypted with AES-256-GCM using a key derived from the same token, and the
// request inside is the normal signed HTTP request (timestamp + nonce + HMAC),
// so the relay can neither read nor forge nor replay commands.

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultRelayURL = "https://ntfy.sh"

func relayKey(token string) []byte {
	h := sha256.Sum256([]byte("pclink-relay-key-v1|" + token))
	return h[:]
}

// relayTopic: side is "pc" (requests to the PC) or "phone" (replies).
func relayTopic(token, side string) string {
	h := sha256.Sum256([]byte("pclink-relay-topic-v1|" + side + "|" + token))
	return "pclink_" + hex.EncodeToString(h[:16])
}

func relaySeal(key, plaintext []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plaintext, nil)), nil
}

func relayOpen(key []byte, msg string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(msg))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(data) < gcm.NonceSize() {
		return nil, errors.New("short message")
	}
	return gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
}

type relayEnvelope struct {
	ID      string            `json:"id"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type relayReply struct {
	ID     string `json:"id"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type relayState struct {
	mu        sync.Mutex
	connected bool
	lastError string
	lastMsg   time.Time
}

func (r *relayState) set(connected bool, errMsg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connected, r.lastError = connected, errMsg
}

func (r *relayState) Describe() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connected {
		return "Internet access: on"
	}
	if r.lastError != "" {
		return "Internet access: reconnecting"
	}
	return "Internet access: starting"
}

func (a *App) relayBase() string {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	if a.cfg.RelayURL != "" {
		return strings.TrimRight(a.cfg.RelayURL, "/")
	}
	return defaultRelayURL
}

// relayTopics returns topic -> token for all paired phones, and a signature
// that changes whenever the set of phones changes.
func (a *App) relayTopics() (map[string]string, string) {
	a.cfg.mu.Lock()
	defer a.cfg.mu.Unlock()
	topics := map[string]string{}
	var ids []string
	for id, d := range a.cfg.Devices {
		topics[relayTopic(d.Token, "pc")] = d.Token
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return topics, strings.Join(ids, ",")
}

var relayHTTP = &http.Client{Timeout: 20 * time.Second}

func (a *App) relayPublish(topic, msg string, cache bool) error {
	req, err := http.NewRequest(http.MethodPost, a.relayBase()+"/"+topic, strings.NewReader(msg))
	if err != nil {
		return err
	}
	if !cache {
		req.Header.Set("Cache", "no")
	}
	resp, err := relayHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("relay answered HTTP %d", resp.StatusCode)
	}
	return nil
}

func (a *App) handleRelayMessage(token, msg string) {
	key := relayKey(token)
	plain, err := relayOpen(key, msg)
	if err != nil {
		return // not for us / corrupted
	}
	var env relayEnvelope
	if err := json.Unmarshal(plain, &env); err != nil || env.ID == "" || !strings.HasPrefix(env.Path, "/") {
		return
	}
	req := httptest.NewRequest(env.Method, env.Path, strings.NewReader(env.Body))
	for k, v := range env.Headers {
		req.Header.Set(k, v)
	}
	req.RemoteAddr = "relay:0"
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	out, _ := json.Marshal(relayReply{ID: env.ID, Status: rec.Code, Body: rec.Body.String()})
	sealed, err := relaySeal(key, out)
	if err != nil {
		return
	}
	if err := a.relayPublish(relayTopic(token, "phone"), sealed, false); err != nil {
		log.Printf("relay reply: %v", err)
	}
}

// relayLoop keeps one long-lived subscription to the topics of all paired phones.
func (a *App) relayLoop() {
	stream := &http.Client{} // no timeout: long-lived stream (ntfy sends keepalives)
	since := strconv.FormatInt(time.Now().Unix(), 10)
	backoff := 2 * time.Second
	for {
		topics, sig := a.relayTopics()
		if len(topics) == 0 {
			a.relay.set(false, "")
			time.Sleep(5 * time.Second)
			continue
		}
		names := make([]string, 0, len(topics))
		for t := range topics {
			names = append(names, t)
		}
		sort.Strings(names)

		ctx, cancel := context.WithCancel(context.Background())
		go func() { // restart the stream when phones are paired/unpaired
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if _, s := a.relayTopics(); s != sig {
						cancel()
						return
					}
				}
			}
		}()

		url := a.relayBase() + "/" + strings.Join(names, ",") + "/json?since=" + since
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := stream.Do(req)
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("relay answered HTTP %d", resp.StatusCode)
			resp.Body.Close()
		}
		if err != nil {
			cancel()
			if ctx.Err() == nil {
				a.relay.set(false, err.Error())
				log.Printf("relay: %v (retrying in %s)", err, backoff)
				time.Sleep(backoff)
				if backoff < time.Minute {
					backoff *= 2
				}
			}
			continue
		}
		a.relay.set(true, "")
		backoff = 2 * time.Second
		log.Printf("relay: connected to %s for %d phone(s)", a.relayBase(), len(names))
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			var m struct {
				ID      string `json:"id"`
				Event   string `json:"event"`
				Topic   string `json:"topic"`
				Message string `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil || m.Event != "message" {
				continue
			}
			since = m.ID
			if token, ok := topics[m.Topic]; ok {
				go a.handleRelayMessage(token, m.Message)
			}
		}
		resp.Body.Close()
		cancel()
		a.relay.set(false, "stream closed")
		time.Sleep(time.Second)
	}
}
