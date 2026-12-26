package main

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave4ValidateImportedDataBadDSN(t *testing.T) {
	err := validateImportedData("postgres://invalid-host-xyz:1/db?connect_timeout=1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to connect")
}

func TestWave4OpenDBSourceBadDSN(t *testing.T) {
	_, err := openDBSource("postgres://invalid-host-xyz:1/db?connect_timeout=1")
	require.Error(t, err)
}

func TestWave4DBSourceCountOnClosedDB(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://invalid-host-xyz:1/db")
	require.NoError(t, err)
	s := &dbSource{db: db, driver: "postgres"}
	_, err = s.count("users")
	require.Error(t, err, "count on unreachable DB must error, not report 0")
	_ = db.Close()
}
