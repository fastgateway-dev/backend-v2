-- Intentionally a no-op: the up migration is one-way. The cleared rows cannot be
-- told apart from domains that were saved with optional=false.
SELECT 1;
