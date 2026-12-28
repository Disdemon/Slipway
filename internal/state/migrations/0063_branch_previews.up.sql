-- Previews of a branch or of an image, beside those of pull requests. See
-- docs/adr/0105-branch-and-image-previews.md.
ALTER TABLE previews ADD COLUMN kind text NOT NULL DEFAULT 'pull_request'
    CHECK (kind IN ('pull_request', 'branch', 'image'));
-- The service that runs image in an image's preview.
ALTER TABLE previews ADD COLUMN service text NOT NULL DEFAULT '';
ALTER TABLE previews ADD COLUMN image text NOT NULL DEFAULT '';

-- Only a pull request's has a number.
ALTER TABLE previews DROP CONSTRAINT previews_pr_check;
ALTER TABLE previews ADD CONSTRAINT previews_pr_check CHECK ((kind = 'pull_request') = (pr > 0));
ALTER TABLE previews DROP CONSTRAINT previews_project_id_repository_pr_key;
CREATE UNIQUE INDEX previews_of_pull_request ON previews (project_id, repository, pr) WHERE kind = 'pull_request';
CREATE UNIQUE INDEX previews_of_branch ON previews (project_id, repository, branch) WHERE kind = 'branch';
CREATE UNIQUE INDEX previews_of_image ON previews (project_id, service, image) WHERE kind = 'image';
