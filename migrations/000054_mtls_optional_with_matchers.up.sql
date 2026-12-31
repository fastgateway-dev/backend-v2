-- Optional mTLS combined with SAN or certificate-hash matchers is now rejected:
-- on Envoy Gateway 1.10 the matchers still require a client certificate, so
-- "optional" was never true. Make saved domain settings say so.
--
-- jsonb_array_length raises on anything but an array (a JSON null included) and
-- Postgres does not promise to evaluate AND/OR left to right, so the type check
-- sits in a CASE.
UPDATE client_traffic_policies
SET config = jsonb_set(config, '{mtls,optional}', 'false')
WHERE (config->'mtls'->>'optional')::boolean IS TRUE
  AND (CASE WHEN jsonb_typeof(config->'mtls'->'sanWhitelist') = 'array'
            THEN jsonb_array_length(config->'mtls'->'sanWhitelist') ELSE 0 END > 0
    OR CASE WHEN jsonb_typeof(config->'mtls'->'hashWhitelist') = 'array'
            THEN jsonb_array_length(config->'mtls'->'hashWhitelist') ELSE 0 END > 0);
