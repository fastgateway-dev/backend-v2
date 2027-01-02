-- The Envoy dynamic modules each gateway template has deployed, per route or
-- domain. Kept apart from envoy_extension_policies, which already holds
-- changes that still wait for approval.
--
-- route_id and domain_id have no foreign key: a row must outlive its owner's
-- row until the gateway template no longer lists the file.
CREATE TABLE dynamic_module_uses (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    domain_template_id UUID NOT NULL REFERENCES domain_templates(id) ON DELETE CASCADE,
    route_id           UUID,
    domain_id          UUID,
    name               VARCHAR(253)  NOT NULL,
    url                VARCHAR(4096) NOT NULL,
    sha256             CHAR(64)      NOT NULL,
    registered         BOOLEAN       NOT NULL,
    created_at         TIMESTAMPTZ   NOT NULL DEFAULT now(),
    CHECK ((route_id IS NULL) <> (domain_id IS NULL))
);
CREATE UNIQUE INDEX idx_dynamic_module_uses_route ON dynamic_module_uses (domain_template_id, route_id, name) WHERE route_id IS NOT NULL;
CREATE UNIQUE INDEX idx_dynamic_module_uses_domain ON dynamic_module_uses (domain_template_id, domain_id, name) WHERE domain_id IS NOT NULL;

-- Files an admin stopped on a gateway template.
CREATE TABLE stopped_dynamic_modules (
    domain_template_id UUID NOT NULL REFERENCES domain_templates(id) ON DELETE CASCADE,
    sha256             CHAR(64) NOT NULL,
    stopped_by         UUID REFERENCES users(id) ON DELETE SET NULL,
    stopped_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (domain_template_id, sha256)
);
