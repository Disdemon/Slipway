-- When what a plan is doing now began: its run, or its undo, which may come
-- days after it was approved. One that began long ago was cut off.
ALTER TABLE ai_plans ADD COLUMN started_at timestamptz;
