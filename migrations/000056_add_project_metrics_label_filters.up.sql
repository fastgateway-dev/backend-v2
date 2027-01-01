ALTER TABLE projects ADD COLUMN metrics_label_filters JSONB NOT NULL DEFAULT '{}';
