package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/akshat3021/GateFlow/internal/config"
)

//go:embed redis_limit.lua
var redisLimitScript string

// A small RESP2 client for exactly one EVAL per decision. No retries, queued
// requests, background goroutines or general-purpose Redis command interface.
type redisStore struct {
	address, namespace string
	timeout            time.Duration
	slots              chan struct{}
}

func newRedisStore(c config.RedisConfig) *redisStore {
	return &redisStore{
		address: c.Address, namespace: c.Namespace, timeout: c.Timeout.Duration,
		slots: make(chan struct{}, 32),
	}
}

type redisLimiter struct {
	store                     *redisStore
	key, interval, burst, max string
}

func newRedisLimiter(store *redisStore, r config.Route) *redisLimiter {
	l := r.RateLimit
	// Policy versions deliberately have separate state; identical configuration
	// and namespace on multiple instances share the same key.
	fingerprint := sha256.Sum256([]byte(fmt.Sprintf("%q:%d:%d:%d:%q",
		r.PathPrefix, l.RequestsPerSecond, l.Burst, l.MaxClients, r.APIKeyEnvs)))
	interval := (1000000 + l.RequestsPerSecond - 1) / l.RequestsPerSecond
	return &redisLimiter{
		store: store, key: fmt.Sprintf("gateflow:rl:v1:%s:%x", store.namespace, fingerprint),
		interval: strconv.Itoa(interval), burst: strconv.Itoa(l.Burst), max: strconv.Itoa(l.MaxClients),
	}
}

func (l *redisLimiter) allow(ctx context.Context, id string) (bool, time.Duration, error) {
	// API-key identities are indexes, never the credential itself. IP identities
	// are hashed, not anonymous, and neither value is sent to logs.
	member := fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	return l.store.eval(ctx, l.key, member, l.interval, l.burst, l.max)
}

func redisCommand(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(arg), arg)
	}
	return b.String()
}

func readRedisInteger(r *bufio.Reader) (int64, error) {
	line, err := r.ReadSlice('\n')
	if err != nil || len(line) < 4 || line[0] != ':' || line[len(line)-2] != '\r' {
		return 0, errors.New("invalid Redis integer")
	}
	return strconv.ParseInt(string(line[1:len(line)-2]), 10, 64)
}

func readRedisDecision(r *bufio.Reader) (bool, time.Duration, error) {
	line, err := r.ReadSlice('\n')
	if err != nil || string(line) != "*2\r\n" {
		return false, 0, errors.New("invalid Redis decision")
	}
	allowed, err := readRedisInteger(r)
	if err != nil {
		return false, 0, err
	}
	retry, err := readRedisInteger(r)
	// The maximum legal full-bucket refill is 10,000 seconds. A longer
	// wait (e.g. extreme backward clock adjustment) is a store failure.
	if err != nil || allowed < 0 || allowed > 1 || retry < 0 || retry > 10000000 ||
		(allowed == 1 && retry != 0) || (allowed == 0 && retry == 0) {
		return false, 0, errors.New("invalid Redis decision")
	}
	return allowed == 1, time.Duration(retry) * time.Millisecond, nil
}

func (s *redisStore) eval(parent context.Context, key, id, interval, burst, max string) (bool, time.Duration, error) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return false, 0, errors.New("Redis admission capacity exhausted")
	}
	ctx, cancel := context.WithTimeout(parent, s.timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return false, 0, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return false, 0, err
	}
	command := redisCommand("EVAL", redisLimitScript, "1", key, id, interval, burst, max)
	if n, err := io.WriteString(conn, command); err != nil {
		return false, 0, err
	} else if n != len(command) {
		return false, 0, io.ErrShortWrite
	}
	return readRedisDecision(bufio.NewReaderSize(conn, 128))
}
