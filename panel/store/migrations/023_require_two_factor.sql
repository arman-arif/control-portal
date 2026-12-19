-- An account (its owner's row) can require two-factor login of everyone on
-- the team: a person without it can only set it up.
ALTER TABLE users ADD COLUMN require_2fa BOOLEAN NOT NULL DEFAULT false;
