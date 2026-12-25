package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type Config struct {
	Listen       string         `json:"listen"`
	PasswordHash string         `json:"password_hash"`
	TLSCert      string         `json:"tls_cert"`
	TLSKey       string         `json:"tls_key"`
	IntervalSec  int            `json:"interval_seconds"`
	Services     []string       `json:"watch_services"`
	LogFiles     []string       `json:"log_files"`
	LogExclude   []string       `json:"log_exclude"`
	Alerts       AlertConfig    `json:"alerts"`
	Notify       NotifyConfig   `json:"notify"`
	Phone        PhoneConfig    `json:"phone"`
	Servers      []ServerConfig `json:"servers"`
}

type AlertConfig struct {
	CPUPercent       float64 `json:"cpu_percent"`
	MemPercent       float64 `json:"mem_percent"`
	DiskPercent      float64 `json:"disk_percent"`
	SustainedSec     int     `json:"sustained_seconds"`
	BruteForceCount  int     `json:"bruteforce_attempts"`
	BruteForceWindow int     `json:"bruteforce_window_minutes"`
	OnLogin          bool    `json:"on_login"`
}

type NotifyConfig struct {
	MinLevel       string `json:"min_level"`
	Webhook        string `json:"webhook_url"`
	TelegramToken  string `json:"telegram_token"`
	TelegramChatID string `json:"telegram_chat_id"`
}

func defaultConfig() Config {
	return Config{
		Listen:      "127.0.0.1:8765",
		IntervalSec: 2,
		Services:    []string{},
		LogFiles:    []string{},
		LogExclude:  []string{"[UFW BLOCK]"},
		Alerts: AlertConfig{CPUPercent: 90, MemPercent: 90, DiskPercent: 90, SustainedSec: 60,
			BruteForceCount: 5, BruteForceWindow: 10, OnLogin: true},
		Notify:  NotifyConfig{MinLevel: "info"},
		Phone:   PhoneConfig{Serials: []string{}},
		Servers: []ServerConfig{},
	}
}

func (c *Config) validate() error {
	if c.IntervalSec < 1 || c.IntervalSec > 60 {
		return errors.New("interval_seconds debe estar entre 1 y 60")
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return errors.New("tls_cert y tls_key deben configurarse juntos")
	}
	if c.Alerts.BruteForceCount < 1 || c.Alerts.BruteForceWindow < 1 {
		return errors.New("bruteforce_attempts y bruteforce_window_minutes deben ser mayores que 0")
	}
	names := map[string]bool{}
	for _, s := range c.Servers {
		if s.Name == "" || s.URL == "" || names[s.Name] {
			return errors.New("cada entrada de servers necesita url y un name único")
		}
		names[s.Name] = true
	}
	if levelRank(c.Notify.MinLevel) < 0 {
		return errors.New("notify.min_level debe ser info, warning o critical")
	}
	return nil
}

func systemDir() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("ProgramData"), "srvmon")
	}
	return "/etc/srvmon"
}

func userConfigPath() string {
	d, err := os.UserConfigDir()
	if err != nil {
		return "srvmon.json"
	}
	return filepath.Join(d, "srvmon", "config.json")
}

func systemConfigPath() string { return filepath.Join(systemDir(), "config.json") }

// findConfig devuelve la ruta indicada, la del sistema si es legible, o la del usuario.
func findConfig(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if f, err := os.Open(systemConfigPath()); err == nil {
		f.Close()
		return systemConfigPath()
	}
	if isAdmin() {
		return systemConfigPath()
	}
	return userConfigPath()
}

// systemConfigHidden indica que hay una instalación cuya configuración este
// usuario no puede leer. Seguir con otra daría respuestas engañosas.
func systemConfigHidden(explicit string) bool {
	if explicit != "" {
		return false
	}
	_, err := os.Stat(systemConfigPath())
	return errors.Is(err, fs.ErrPermission)
}

// loadConfig usa valores por defecto si el archivo no existe.
func loadConfig(path string) (Config, bool, error) {
	c := defaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	// El Bloc de notas de Windows puede guardar con BOM.
	if err := json.Unmarshal([]byte(strings.TrimPrefix(string(b), "\ufeff")), &c); err != nil {
		return c, true, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return c, true, fmt.Errorf("%s: %w", path, err)
	}
	return c, true, nil
}

func saveConfig(path string, c Config) error {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if path == systemConfigPath() {
		if err := protectDir(dir); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// stateDir es donde se guarda el historial de alertas.
func stateDir(configPath string) string {
	if d := os.Getenv("STATE_DIRECTORY"); d != "" { // lo define systemd
		return d
	}
	if configPath == systemConfigPath() && runtime.GOOS != "windows" {
		return "/var/lib/srvmon"
	}
	return filepath.Dir(configPath)
}

const pbkdf2Iter = 600000

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	k, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	e := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iter, e.EncodeToString(salt), e.EncodeToString(k)), nil
}

func checkPassword(hash, pw string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(p[2])
	want, err3 := base64.RawStdEncoding.DecodeString(p[3])
	if err != nil || err2 != nil || err3 != nil || iter < 1 || len(want) != 32 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, 32)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// ensureConfig crea la configuración si falta. Devuelve la contraseña generada,
// o "" si ya había una.
func ensureConfig(path, listen string) (string, error) {
	c, _, err := loadConfig(path)
	if err != nil {
		return "", err
	}
	if listen != "" {
		c.Listen = listen
	}
	pw := ""
	if c.PasswordHash == "" {
		pw = rand.Text()[:20]
		if c.PasswordHash, err = hashPassword(pw); err != nil {
			return "", err
		}
	}
	return pw, saveConfig(path, c)
}
