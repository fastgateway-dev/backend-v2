-- Optional mTLS combined with SAN or certificate-hash matchers is now rejected:
-- on Envoy Gateway 1.10 the matchers still require a client certificate, so
-- "optional" was never true. Make saved domain settings say so.
UPDATE client_traffic_policies
SET config = jsonb_set(config, '{mtls,optional}', 'false')
WHERE (config->'mtls'->>'optional')::boolean IS TRUE
  AND (jsonb_array_length(COALESCE(config->'mtls'->'sanWhitelist','[]')) > 0
    OR jsonb_array_length(COALESCE(config->'mtls'->'hashWhitelist','[]')) > 0);
