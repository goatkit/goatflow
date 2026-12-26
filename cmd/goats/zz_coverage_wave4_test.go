package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/goatkit/goatflow/internal/platform/config"
)

func TestWave4DefaultStartupDepsAllPopulated(t *testing.T) {
	d := defaultStartupDeps()
	assert.NotNil(t, d.Getenv)
	assert.NotNil(t, d.CheckRoot)
	assert.NotNil(t, d.OpenDB)
	assert.NotNil(t, d.ValidateSecrets)
	assert.NotNil(t, d.NewCache)
	assert.NotNil(t, d.ConfigureStorage)
	assert.NotNil(t, d.NewServer)
	assert.NotNil(t, d.Listen)
	assert.NotNil(t, d.NotifySignals)
	assert.NotNil(t, d.StopSignals)
	assert.NotNil(t, d.DrainTimeout)
	assert.NotNil(t, d.RunRunner)
	assert.NotNil(t, d.StartupVips)
	assert.NotNil(t, d.ShutdownVips)
	// Idempotent: defaults on an already-populated set are preserved.
	custom := func(string) string { return "custom" }
	d.Getenv = custom
	assert.Equal(t, "custom", d.withDefaults().Getenv("X"))
}

func TestWave4InitValkeyCacheDisabledReturnsNil(t *testing.T) {
	assert.Nil(t, initValkeyCache(nil))
	assert.Nil(t, initValkeyCache(&config.Config{}))
}

