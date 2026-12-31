-- Fixes of an app's code, which the AI writes when asked and which become a
-- pull request once approved. See docs/adr/0116-code-fixes.md.
ALTER TABLE ai_plans DROP CONSTRAINT ai_plans_status_check;
ALTER TABLE ai_plans ADD CONSTRAINT ai_plans_status_check
    CHECK (status IN ('no_action', 'writing', 'proposed', 'blocked', 'running', 'succeeded',
                      'failed', 'denied', 'expired', 'undoing', 'undone'));
-- The plan is such a fix.
ALTER TABLE ai_plans ADD COLUMN code boolean NOT NULL DEFAULT false;
-- The AI found the cause in the app's code, so one can be asked for.
ALTER TABLE ai_plans ADD COLUMN code_fix boolean NOT NULL DEFAULT false;

-- The changed files, until the pull request is open. The plan's step holds
-- the difference people read.
CREATE TABLE ai_plan_files (
    plan_id    bigint NOT NULL REFERENCES ai_plans (id) ON DELETE CASCADE,
    path       text NOT NULL,
    content    text NOT NULL,
    created    boolean NOT NULL,
    executable boolean NOT NULL,
    PRIMARY KEY (plan_id, path)
);
