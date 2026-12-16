package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	opcda "github.com/dalugm/gopcda"
)

const (
	defaultCommandTimeout = 180 * time.Second
	cleanupTimeout        = 10 * time.Second
)

func loadConfig(
	command string,
	getenv func(string) string,
) (opcda.ServerConfig, time.Duration, error) {
	cfg := opcda.ServerConfig{
		Host:           getenv("OPCDA_HOST"),
		Domain:         getenv("OPCDA_DOMAIN"),
		Username:       getenv("OPCDA_USERNAME"),
		Password:       getenv("OPCDA_PASSWORD"),
		CLSID:          getenv("OPCDA_CLSID"),
		ProgID:         getenv("OPCDA_PROGID"),
		NetworkTimeout: opcda.DefaultNetworkTimeout,
	}
	if strings.TrimSpace(cfg.Host) == "" {
		return cfg, 0, errors.New("set OPCDA_HOST to the server hostname or IP address")
	}
	if command == "servers" {
		cfg.CLSID, cfg.ProgID = "", ""
	} else if cfg.CLSID == "" && cfg.ProgID == "" {
		return cfg, 0, errors.New("set OPCDA_CLSID or OPCDA_PROGID (see opcda servers)")
	}
	switch getenv("OPCDA_AUTH") {
	case "", "ntlm":
		cfg.AuthMode = opcda.AuthNTLM
	case "anonymous":
		if cfg.Username != "" || cfg.Password != "" || cfg.Domain != "" {
			return cfg, 0, errors.New(
				"unset OPCDA_USERNAME, OPCDA_PASSWORD and OPCDA_DOMAIN for anonymous access",
			)
		}
		cfg.AuthMode = opcda.AuthAnonymous
	default:
		return cfg, 0, errors.New("OPCDA_AUTH must be ntlm or anonymous")
	}
	timeout := defaultCommandTimeout
	if value := getenv("OPCDA_TIMEOUT"); value != "" {
		var err error
		timeout, err = time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			return cfg, 0, errors.New("OPCDA_TIMEOUT must be a positive duration such as 180s")
		}
	}
	if value := getenv("OPCDA_NETWORK_TIMEOUT"); value != "" {
		var err error
		cfg.NetworkTimeout, err = time.ParseDuration(value)
		if err != nil || cfg.NetworkTimeout <= 0 {
			return cfg, 0, errors.New(
				"OPCDA_NETWORK_TIMEOUT must be a positive duration such as 30s",
			)
		}
	}
	var err error
	switch command {
	case "read", "watch":
		cfg.BatchSize, err = loadSize(getenv, "OPCDA_BATCH_SIZE")
	case "browse":
		cfg.BrowsePageSize, err = loadSize(getenv, "OPCDA_BROWSE_PAGE_SIZE")
	}
	if err != nil {
		return cfg, 0, err
	}
	return cfg, timeout, nil
}

func loadSize(getenv func(string) string, name string) (int, error) {
	value := getenv(name)
	if value == "" {
		return 0, nil
	}
	size, err := strconv.Atoi(value)
	if err != nil || size <= 0 || uint64(size) > math.MaxUint32 {
		return 0, fmt.Errorf("%s must be a positive integer up to 4294967295", name)
	}
	return size, nil
}
