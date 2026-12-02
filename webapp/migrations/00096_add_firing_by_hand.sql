-- Firings a person asked for on the Records page (behaviours.go): the
-- behaviours ticked run on the records ticked, whatever fires them, to
-- bring the other system the struct mirrors up to date with the records as
-- they stand. Such a firing is by_hand; fired_by is who asked, NULL without
-- sign-in, keeping no key, as a firing outlives who asked for it. It names
-- the record's latest change as it starts, the record as its run is given
-- it, so the record's history lists it there.

-- +goose Up
ALTER TABLE behaviour_firings
  ADD COLUMN by_hand BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN fired_by BIGINT DEFAULT NULL;

-- Going down loses which firings a person asked for, and who, so they read
-- as fired by the change they name.
-- +goose Down
-- As every migration since projects came in, going down is refused while a
-- project but Legacy is left, as going further down would lose which
-- project everything was in: the row inserted fails its check, which says
-- so.
DROP TEMPORARY TABLE IF EXISTS projects_down;
CREATE TEMPORARY TABLE projects_down (others BIGINT NOT NULL,
  CONSTRAINT `delete every project but Legacy before migrating down` CHECK (others = 0));
INSERT INTO projects_down SELECT COUNT(*) FROM projects WHERE id <> 1;
DROP TEMPORARY TABLE projects_down;

ALTER TABLE behaviour_firings DROP COLUMN fired_by, DROP COLUMN by_hand;
