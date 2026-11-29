-- A shared struct's behaviours (behaviours.go): a flow run on a record of
-- the struct whenever it enters one of the states named, or one of the
-- fields named changes, or, naming neither, whenever it changes, to tell
-- another system, such as moving the Jira issue a ticket stands for to In
-- Progress. A behaviour changes nothing here: its runs store nothing.
--
-- Each change of a record that fires one is a firing, waiting a moment for
-- the record to settle (the state a step's rules give it after it wrote
-- it), then started as a run once no earlier firing of the same behaviour
-- on the same record is going, so another system hears of the changes in
-- the order they came. A firing names the change, whose record as it stood
-- then the run is given; one that couldn't start says why.
--
-- runs.behaviour_id names the behaviour a run was started by, which keeps
-- it, and every run inside it, from storing anything; it keeps no key, as
-- a run outlives the behaviour that started it.

-- +goose Up
CREATE TABLE behaviours (
  id BIGINT NOT NULL AUTO_INCREMENT,
  project_id BIGINT NOT NULL,
  -- The struct whose records fire it, and the flow it runs.
  struct_id BIGINT NOT NULL,
  flow_id BIGINT NOT NULL,
  -- The states a record entering fires it, and the fields one changing
  -- does, by name; neither, any change.
  states JSON NOT NULL,
  fields JSON NOT NULL,
  enabled BOOLEAN NOT NULL DEFAULT TRUE,
  -- Whoever added it, or last changed which flow it runs or turned it on,
  -- for whom its runs are, as a webhook's are.
  created_by BIGINT DEFAULT NULL,
  created_at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  UNIQUE KEY behaviours_id_project (id, project_id),
  KEY behaviours_struct_project (struct_id, project_id),
  KEY behaviours_flow_project (flow_id, project_id),
  CONSTRAINT behaviours_struct_project FOREIGN KEY (struct_id, project_id) REFERENCES flows (id, project_id) ON DELETE CASCADE,
  CONSTRAINT behaviours_flow_project FOREIGN KEY (flow_id, project_id) REFERENCES flows (id, project_id) ON DELETE CASCADE
);

CREATE TABLE behaviour_firings (
  id BIGINT NOT NULL AUTO_INCREMENT,
  project_id BIGINT NOT NULL,
  behaviour_id BIGINT NOT NULL,
  record_id BIGINT NOT NULL,
  -- The change of the record that fired it (record_changes), which goes
  -- with it while it waits.
  change_id BIGINT NOT NULL,
  -- pending until due_at, then started, naming its run, or skipped, saying
  -- why in reason.
  status VARCHAR(16) NOT NULL DEFAULT 'pending',
  due_at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  run_id BIGINT DEFAULT NULL,
  reason VARCHAR(1024) NOT NULL DEFAULT '',
  created_at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id),
  KEY behaviour_firings_due (status, due_at),
  KEY behaviour_firings_record (behaviour_id, record_id, id),
  KEY behaviour_firings_change (change_id),
  KEY behaviour_firings_run (run_id),
  KEY behaviour_firings_behaviour_project (behaviour_id, project_id),
  KEY behaviour_firings_record_project (record_id, project_id),
  CONSTRAINT behaviour_firings_behaviour_project FOREIGN KEY (behaviour_id, project_id) REFERENCES behaviours (id, project_id) ON DELETE CASCADE,
  CONSTRAINT behaviour_firings_record_project FOREIGN KEY (record_id, project_id) REFERENCES shared_records (id, project_id)
);

ALTER TABLE runs ADD COLUMN behaviour_id BIGINT DEFAULT NULL;

-- Going down loses every struct's behaviours and what they fired; the runs
-- they started stay, as runs started by a person.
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

ALTER TABLE runs DROP COLUMN behaviour_id;
DROP TABLE behaviour_firings;
DROP TABLE behaviours;
