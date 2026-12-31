DROP TABLE ai_plan_files;
DELETE FROM ai_plans WHERE code;
ALTER TABLE ai_plans DROP COLUMN code_fix;
ALTER TABLE ai_plans DROP COLUMN code;
ALTER TABLE ai_plans DROP CONSTRAINT ai_plans_status_check;
ALTER TABLE ai_plans ADD CONSTRAINT ai_plans_status_check
    CHECK (status IN ('no_action', 'proposed', 'blocked', 'running', 'succeeded',
                      'failed', 'denied', 'expired', 'undoing', 'undone'));
