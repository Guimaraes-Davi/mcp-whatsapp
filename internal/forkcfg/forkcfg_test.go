package forkcfg

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoad_EmptyMeansUpstream(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PairPhone != "" || cfg.MaxMediaBytes != 0 || cfg.MaxUploadBytes != 0 ||
		cfg.MaxSendsPerHour != 0 || cfg.MaxChatsPerHour != 0 ||
		len(cfg.AllowedHosts)+len(cfg.BlockedChats)+len(cfg.DisabledTools) != 0 {
		t.Fatalf("empty environment must keep upstream defaults, got %+v", cfg)
	}
}

func TestLoad_ParsesEverything(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		EnvPairPhone:       "+5585999998888",
		EnvAllowedHosts:    "whatsapp, Zap-Interno",
		EnvMaxMediaMB:      "10",
		EnvMaxUploadKB:     "512",
		EnvBlockedChats:    "5511988887777, 120363000000000000@g.us,+5521977776666",
		EnvMaxSendsPerHour: "30",
		EnvMaxChatsPerHour: "15",
		EnvDisabledTools:   "leave_group, block_contact",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PairPhone != "5585999998888" {
		t.Errorf("PairPhone = %q", cfg.PairPhone)
	}
	if strings.Join(cfg.AllowedHosts, ",") != "whatsapp,zap-interno" {
		t.Errorf("AllowedHosts = %v", cfg.AllowedHosts)
	}
	if cfg.MaxMediaBytes != 10<<20 || cfg.MaxUploadBytes != 512<<10 {
		t.Errorf("sizes = %d / %d", cfg.MaxMediaBytes, cfg.MaxUploadBytes)
	}
	if strings.Join(cfg.BlockedChats, ",") != "5511988887777,120363000000000000@g.us,5521977776666" {
		t.Errorf("BlockedChats = %v", cfg.BlockedChats)
	}
	if cfg.MaxSendsPerHour != 30 || cfg.MaxChatsPerHour != 15 {
		t.Errorf("hourly = %d / %d", cfg.MaxSendsPerHour, cfg.MaxChatsPerHour)
	}
	if strings.Join(cfg.DisabledTools, ",") != "leave_group,block_contact" {
		t.Errorf("DisabledTools = %v", cfg.DisabledTools)
	}
}

func TestLoad_RejectsInvalidValues(t *testing.T) {
	cases := map[string]string{
		EnvPairPhone:       "(85) 99999-8888",
		EnvAllowedHosts:    "whatsapp:8765",
		EnvMaxMediaMB:      "0",
		EnvMaxUploadKB:     "701",
		EnvBlockedChats:    "joao",
		EnvMaxSendsPerHour: "-1",
		EnvMaxChatsPerHour: "dez",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			if _, err := Load(env(map[string]string{key: value})); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("%s=%q: err = %v, want an error naming the variable", key, value, err)
			}
		})
	}
}

func TestLoad_UploadCapFitsRequestBody(t *testing.T) {
	// base64 of the largest allowed upload plus a generous JSON-RPC envelope
	// must stay under the daemon's 1 MiB request body cap.
	encoded := (MaxUploadKBLimit*1024 + 2) / 3 * 4
	if encoded+16*1024 > 1<<20 {
		t.Fatalf("MaxUploadKBLimit too large: %d bytes of base64", encoded)
	}
}

func TestMaskPhone(t *testing.T) {
	for in, want := range map[string]string{
		"5585999998888":                   "55*******8888",
		"5585999998888:12@s.whatsapp.net": "55*******8888",
		"1234":                            "****",
	} {
		if got := MaskPhone(in); got != want {
			t.Errorf("MaskPhone(%q) = %q, want %q", in, got, want)
		}
	}
}
