package config

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
)

type Config struct {
	Listen    string
	Port      string
	APISecret string
}

var defaultPort = "59232"
var defaultListen = "0.0.0.0"

// ErrMissingAPISecret is returned by Load when no API secret is configured.
var ErrMissingAPISecret = errors.New("API_SECRET or API_SECRET_FILE environment variable is required for security purposes; set one before starting the server")

// ErrConflictingAPISecret is returned by ResolveAPISecret when both API_SECRET and API_SECRET_FILE are set.
var ErrConflictingAPISecret = errors.New("API_SECRET and API_SECRET_FILE are both set; set only one")

// MinRecommendedSecretLength is the length below which Capture warns that the API secret is easy to guess.
const MinRecommendedSecretLength = 16

// ResolveAPISecret returns the API secret given directly, or read from secretFile when that is set.
// A file keeps the secret out of the process environment, for example as a Docker or Kubernetes secret.
func ResolveAPISecret(secret, secretFile string) (string, error) {
	if secretFile == "" {
		return secret, nil
	}
	if secret != "" {
		return "", ErrConflictingAPISecret
	}
	data, err := os.ReadFile(secretFile)
	if err != nil {
		return "", fmt.Errorf("reading API_SECRET_FILE: %w", err)
	}
	// Files written by editors and echo end in a newline, which is not part of the secret.
	return strings.TrimRight(string(data), "\r\n"), nil
}

// Load builds the configuration, filling in defaults, and reports invalid values as an error.
func Load(port string, apiSecret string, listen string) (*Config, error) {
	// A secret of only whitespace is as good as none. A real secret is used as given, not trimmed.
	if strings.TrimSpace(apiSecret) == "" {
		return nil, ErrMissingAPISecret
	}
	if listen == "" {
		listen = defaultListen
	}
	if port == "" {
		port = defaultPort
	}
	return &Config{
		Listen:    listen,
		Port:      port,
		APISecret: apiSecret,
	}, nil
}

// NewConfig is Load for callers that cannot handle an error: it exits the process instead.
func NewConfig(port string, apiSecret string, listen string) *Config {
	config, err := Load(port, apiSecret, listen)
	if err != nil {
		log.Fatalln(err)
	}
	return config
}

func Default() *Config {
	return &Config{
		Listen:    defaultListen,
		Port:      defaultPort,
		APISecret: "",
	}
}
