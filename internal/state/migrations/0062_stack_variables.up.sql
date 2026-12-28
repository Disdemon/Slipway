-- The variables a stack's Compose file asks for, as ${NAME}, sealed with its
-- project's key. See docs/adr/0104-moving-in.md.
ALTER TABLE stacks ADD COLUMN variables jsonb;
