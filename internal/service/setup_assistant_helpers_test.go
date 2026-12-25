package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetupDB_ToIntIDCoercions(t *testing.T) {
	assert.Equal(t, 7, toIntID(int(7)))
	assert.Equal(t, 8, toIntID(int32(8)))
	assert.Equal(t, 9, toIntID(int64(9)))
	assert.Equal(t, 10, toIntID(uint(10)))
	assert.Equal(t, 11, toIntID(float64(11.9)))
	assert.Equal(t, 0, toIntID("12"))
	assert.Equal(t, 0, toIntID(nil))
}

func TestSetupDB_IsDuplicateErrHeuristic(t *testing.T) {
	assert.False(t, isDuplicateErr(nil))
	assert.False(t, isDuplicateErr(errors.New("connection refused")))
	assert.True(t, isDuplicateErr(errors.New("Error 1062: Duplicate entry 'x' for key")))
	assert.True(t, isDuplicateErr(errors.New("UNIQUE constraint failed: groups.name")))
	assert.True(t, isDuplicateErr(errors.New("pq: duplicate key value violates unique constraint")))
	assert.True(t, isDuplicateErr(errors.New("code 23505: unique violation")))
	assert.True(t, isDuplicateErr(errors.New("row already exists")))
}

func TestSetupDB_OnVariantsOutsideTransaction(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	// createGroupOn / createQueueOn called directly on *sql.DB take the
	// non-transactional repository path used outside OnboardCustomer.
	gid, err := svc.createGroupOn(ctx, db, "Direct", "", 1)
	require.NoError(t, err)
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM groups WHERE id = ?`, gid))
	qid, err := svc.createQueueOn(ctx, db, "Direct Q", gid, "", 1)
	require.NoError(t, err)
	assert.Equal(t, gid, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE id = ?`, qid))
	_, err = svc.createQueueOn(ctx, db, "Bad Q", 999, "", 1)
	require.ErrorIs(t, err, ErrInvalidGroup)

	// createCustomerUser wrapper inserts a row linked to the company.
	require.NoError(t, svc.createCustomerUser(ctx, "ada", "ada@x.example", "ACME", "hash", CustomerUserInput{FirstName: "Ada", LastName: "L"}, 1))
	assert.Equal(t, "hash", setupQueryString(t, db, `SELECT pw FROM customer_user WHERE login = 'ada'`))
	assert.Equal(t, "ACME", setupQueryString(t, db, `SELECT customer_id FROM customer_user WHERE login = 'ada'`))
}
