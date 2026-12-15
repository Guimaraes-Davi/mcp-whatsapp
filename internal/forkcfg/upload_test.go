package forkcfg

import (
	"strings"
	"testing"
	"time"
)

func TestLoadUploads_OffWithoutOrigin(t *testing.T) {
	for _, origin := range []string{"", "  ", "https://"} {
		cfg, err := Load(env(map[string]string{EnvUploadOrigin: origin}))
		if err != nil || cfg.UploadOrigin != "" || cfg.UploadMaxBytes != 0 {
			t.Errorf("origin %q: cfg %+v err %v", origin, cfg, err)
		}
	}
	// docker-compose always passes the tuning defaults: they turn nothing on.
	cfg, err := Load(env(map[string]string{EnvUploadOrigin: "https://", EnvUploadAddr: "0.0.0.0:8768", EnvUploadMaxMB: "100", EnvUploadQuotaMB: "1024", EnvUploadTTLHours: "24"}))
	if err != nil || cfg.UploadOrigin != "" || cfg.UploadMaxBytes != 0 {
		t.Errorf("compose defaults without a domain: %+v %v", cfg, err)
	}
	// A typo still fails at boot.
	if _, err := Load(env(map[string]string{EnvUploadMaxMB: "cem"})); err == nil || !strings.Contains(err.Error(), EnvUploadMaxMB) {
		t.Errorf("typo without origin: %v", err)
	}
}

func TestLoadUploads_Defaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{EnvUploadOrigin: "https://Zap-Arquivos.Example.com/"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UploadOrigin != "https://zap-arquivos.example.com" || cfg.UploadHost != "zap-arquivos.example.com" ||
		cfg.UploadAddr != "0.0.0.0:8768" || cfg.UploadMaxBytes != 100<<20 || cfg.UploadQuotaBytes != 1024<<20 ||
		cfg.UploadTTL != 24*time.Hour {
		t.Errorf("defaults: %+v", cfg)
	}
}

func TestLoadUploads_Explicit(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		EnvUploadOrigin:   "https://files.example.com:8443",
		EnvUploadAddr:     "127.0.0.1:9000",
		EnvUploadMaxMB:    "2048",
		EnvUploadQuotaMB:  "4096",
		EnvUploadTTLHours: "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UploadHost != "files.example.com:8443" || cfg.UploadAddr != "127.0.0.1:9000" ||
		cfg.UploadMaxBytes != 2048<<20 || cfg.UploadQuotaBytes != 4096<<20 || cfg.UploadTTL != time.Hour {
		t.Errorf("explicit: %+v", cfg)
	}
}

func TestLoadUploads_Rejects(t *testing.T) {
	origin := "https://files.example.com"
	cases := []map[string]string{
		{EnvUploadOrigin: "http://files.example.com"},
		{EnvUploadOrigin: "files.example.com"},
		{EnvUploadOrigin: "https://files.example.com/u"},
		{EnvUploadOrigin: "https://files.example.com?x=1"},
		{EnvUploadOrigin: "https://files.example.com#x"},
		{EnvUploadOrigin: "https://user@files.example.com"},
		{EnvUploadOrigin: "https://*.example.com"},
		{EnvUploadOrigin: "https://:443"},
		{EnvUploadOrigin: "https://files.example.com:99999"},
		{EnvUploadOrigin: origin, EnvUploadMaxMB: "0"},
		{EnvUploadOrigin: origin, EnvUploadMaxMB: "2049"},
		{EnvUploadOrigin: origin, EnvUploadMaxMB: "dez"},
		{EnvUploadOrigin: origin, EnvUploadQuotaMB: "0"},
		{EnvUploadOrigin: origin, EnvUploadQuotaMB: "50"}, // below the 100 MB per-file default
		{EnvUploadOrigin: origin, EnvUploadQuotaMB: "102401"},
		{EnvUploadOrigin: origin, EnvUploadTTLHours: "0"},
		{EnvUploadOrigin: origin, EnvUploadTTLHours: "721"},
		{EnvUploadOrigin: origin, EnvUploadAddr: "8768"},
		{EnvUploadOrigin: origin, EnvUploadAddr: "0.0.0.0:"},
	}
	for _, c := range cases {
		if _, err := Load(env(c)); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
}
