CREATE TABLE IF NOT EXISTS ss_migrations (version integer PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ss_contributors (
 id text PRIMARY KEY, token_hash text NOT NULL UNIQUE,
 trusted boolean NOT NULL DEFAULT false, admin boolean NOT NULL DEFAULT false,
 disabled boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS ss_invites (
 token_hash text PRIMARY KEY, expires_at timestamptz NOT NULL,
 redeemed boolean NOT NULL DEFAULT false
);
CREATE TABLE IF NOT EXISTS ss_observations (
 id text PRIMARY KEY, contributor_id text NOT NULL REFERENCES ss_contributors(id),
 episode_key text NOT NULL, idempotency_key text NOT NULL, payload_hash text NOT NULL,
 document jsonb NOT NULL, hidden boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(contributor_id,idempotency_key)
);
CREATE INDEX IF NOT EXISTS ss_observations_episode ON ss_observations(episode_key);
CREATE TABLE IF NOT EXISTS ss_votes (
 contributor_id text NOT NULL REFERENCES ss_contributors(id),
 observation_id text NOT NULL REFERENCES ss_observations(id), value integer NOT NULL CHECK(value IN(-1,1)),
 PRIMARY KEY(contributor_id,observation_id)
);
CREATE TABLE IF NOT EXISTS ss_reports (
 contributor_id text NOT NULL REFERENCES ss_contributors(id),
 observation_id text NOT NULL REFERENCES ss_observations(id),
 reason text NOT NULL CHECK(reason IN('incorrect','privacy','abuse')),
 dismissed boolean NOT NULL DEFAULT false,
 PRIMARY KEY(contributor_id,observation_id)
);
CREATE TABLE IF NOT EXISTS ss_usage (
 contributor_id text NOT NULL REFERENCES ss_contributors(id), day date NOT NULL,
 kind text NOT NULL, amount integer NOT NULL,
 PRIMARY KEY(contributor_id,day,kind)
);
CREATE TABLE IF NOT EXISTS ss_audit (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 actor text NOT NULL, target text NOT NULL, action text NOT NULL, reason text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS ss_jobs (
 episode_key text PRIMARY KEY, attempts integer NOT NULL DEFAULT 0,
 available_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO ss_migrations(version) VALUES(1) ON CONFLICT DO NOTHING;
