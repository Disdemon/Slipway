-- Pre-deploy commands (ADR-048): how a deploy's command went, and the end of
-- its output. pre_deploy is '' while it has not finished, and for a deploy
-- that had no command to run. pre_deploy_node and pre_deploy_replica are the
-- server and replica that were handed the command, so no other runs it too.
ALTER TABLE deploys ADD COLUMN pre_deploy text NOT NULL DEFAULT '' CHECK (pre_deploy IN ('', 'succeeded', 'failed'));
ALTER TABLE deploys ADD COLUMN pre_deploy_output text NOT NULL DEFAULT '';
ALTER TABLE deploys ADD COLUMN pre_deploy_node text NOT NULL DEFAULT '';
ALTER TABLE deploys ADD COLUMN pre_deploy_replica integer NOT NULL DEFAULT 0;
