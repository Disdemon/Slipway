-- How each member likes the dashboard to look (ADR-095): a JSON object that
-- only the dashboard reads.
ALTER TABLE users ADD COLUMN prefs jsonb NOT NULL DEFAULT '{}';
