-- A Host Admin can disable a member instead of deleting them: sign-in, sessions, machines,
-- public links and invites stop working, and nothing is removed. Enabling undoes it.
ALTER TABLE users ADD COLUMN disabled_at TEXT;
