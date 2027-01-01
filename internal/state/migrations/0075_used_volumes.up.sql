-- Whose volumes the servers have, or had. A project's volumes stay when it is
-- deleted, and two projects' names can join to the same volume name.
CREATE TABLE used_volumes (
    volume      text PRIMARY KEY,
    project     text NOT NULL,
    environment text NOT NULL
);
