-- The JWT providers a proxy in front of FastGateway can sign people in with.
-- A save replaces the whole list; position is the order they are shown in.
CREATE TABLE sign_in_jwt_providers (
    position    INTEGER PRIMARY KEY CHECK (position BETWEEN 1 AND 10),
    label       VARCHAR(64)  NOT NULL,
    header      VARCHAR(255) NOT NULL,
    issuer      VARCHAR(500) NOT NULL UNIQUE,
    audience    VARCHAR(500) NOT NULL,
    jwks_url    VARCHAR(500) NOT NULL,
    email_claim VARCHAR(255) NOT NULL DEFAULT 'email'
);

ALTER TABLE sso_config ADD COLUMN jwt_enabled BOOLEAN NOT NULL DEFAULT false;
