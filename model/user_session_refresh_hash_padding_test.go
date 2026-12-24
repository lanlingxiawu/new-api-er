package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUserSessionRefreshHashPaddingRefreshAndRevoke(t *testing.T) {
	requireDB(t)
	setupUserSessionTest(t)
	now := time.Now().Unix()
	userID := nextTestID()
	createUserSessionTestUser(t, userID, 1)
	session := newTestUserSession(uniq("refresh-padding"), userID, now)
	session.RefreshHash = "short-current"
	require.NoError(t, CreateUserSession(session))

	stored, err := GetUserSessionBySID(session.SID)
	require.NoError(t, err)
	require.Equal(t, session.RefreshHash, stored.RefreshHash)

	rotated, err := RotateUserSessionRefresh(userID, session.SID, session.RefreshHash, "short-next", now+10, 30*time.Second)
	require.NoError(t, err)
	require.Equal(t, "short-next", rotated.RefreshHash)
	require.Equal(t, session.RefreshHash, rotated.PreviousRefreshHash)

	revoked, err := RevokeUserSessionByRefreshHash(session.SID, "unknown", "logout")
	require.NoError(t, err)
	require.False(t, revoked)
	revoked, err = RevokeUserSessionByRefreshHash(session.SID, "short-next", "logout")
	require.NoError(t, err)
	require.True(t, revoked)
}
