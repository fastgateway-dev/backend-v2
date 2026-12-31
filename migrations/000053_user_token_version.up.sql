-- Every access and refresh token carries the user's token_version. Bumping it
-- revokes all tokens issued before: logout, a password change, an admin
-- password reset and deactivation all bump it.
ALTER TABLE users ADD COLUMN token_version INTEGER NOT NULL DEFAULT 0;
