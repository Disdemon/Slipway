-- Pre-deploy commands (ADR-048): how a deploy's command went, and the end of
-- its output. pre_deploy is '' while it has not finished, and for a deploy
-- that had no command to run.
ALTER TABLE deploys ADD COLUMN pre_deploy text NOT NULL DEFAULT '' CHECK (pre_deploy IN ('', 'succeeded', 'failed'));
ALTER TABLE deploys ADD COLUMN pre_deploy_output text NOT NULL DEFAULT '';
