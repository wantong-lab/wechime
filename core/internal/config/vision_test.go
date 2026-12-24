package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVisionConfigDefaultsValidationAndPersistence(t *testing.T) {
	cfg := Default()
	if cfg.VisionEnabled || cfg.VisionModel != "" || cfg.VisionMaxImagesPerSync != 6 {
		t.Fatalf("vision defaults = %+v", cfg)
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}
	for _, bad := range []int{0, -1, 21} {
		c := Default()
		c.VisionMaxImagesPerSync = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "vision_max_images_per_sync") {
			t.Fatalf("VisionMaxImagesPerSync=%d err = %v", bad, err)
		}
	}
	over := Default()
	over.VisionModel = strings.Repeat("v", 129)
	if err := over.Validate(); err == nil || !strings.Contains(err.Error(), "vision_model") {
		t.Fatalf("overlong vision model err = %v", err)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := mgr.Update(func(c *Config) error {
		c.VisionEnabled = true
		c.VisionModel = " llava:7b "
		c.VisionMaxImagesPerSync = 12
		return nil
	})
	if err != nil {
		t.Fatalf("update vision config: %v", err)
	}
	if !updated.VisionEnabled || updated.VisionModel != "llava:7b" || updated.VisionMaxImagesPerSync != 12 {
		t.Fatalf("updated config = %+v", updated)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"vision_enabled": true`, `"vision_model": "llava:7b"`, `"vision_max_images_per_sync": 12`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("persisted config missing %s: %s", want, data)
		}
	}
	reloaded, err := NewManager(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	cur := reloaded.Current()
	if !cur.VisionEnabled || cur.VisionModel != "llava:7b" || cur.VisionMaxImagesPerSync != 12 {
		t.Fatalf("reloaded config = %+v", cur)
	}
}
