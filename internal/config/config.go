// Copyright (c) 2026 clxtch.dev
package config

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
)

func Optional(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
func Secret(key string) (string, error) {
	inline, file := os.Getenv(key), os.Getenv(key+"_FILE")
	if inline != "" && file != "" {
		return "", errors.New("set only " + key + " or " + key + "_FILE")
	}
	if file != "" {
		data, e := os.ReadFile(file)
		if e != nil {
			return "", e
		}
		inline = strings.TrimRight(string(data), "\r\n")
	}
	if inline == "" {
		return "", errors.New("missing " + key)
	}
	return inline, nil
}
func Integer(key string, fallback int64) (int64, error) {
	return strconv.ParseInt(Optional(key, strconv.FormatInt(fallback, 10)), 10, 64)
}
func Map[K comparable, V any](key string) (map[K]V, error) {
	result := map[K]V{}
	return result, json.Unmarshal([]byte(Optional(key, "{}")), &result)
}
func TLS(ca, cert, key string, server bool) (*tls.Config, error) {
	roots := x509.NewCertPool()
	contents, e := os.ReadFile(ca)
	if e != nil {
		return nil, e
	}
	if !roots.AppendCertsFromPEM(contents) {
		return nil, errors.New("no valid agent CA")
	}
	identity, e := tls.LoadX509KeyPair(cert, key)
	if e != nil {
		return nil, e
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{identity}}
	if server {
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.ClientCAs = roots
	} else {
		cfg.RootCAs = roots
	}
	return cfg, nil
}
