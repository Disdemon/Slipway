-- When the newest certificate a server has connected with expires. One that
-- has expired is renewed for a while, but not an older one than this.
ALTER TABLE nodes ADD COLUMN certificate_expires_at timestamptz;
