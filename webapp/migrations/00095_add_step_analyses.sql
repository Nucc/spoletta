-- Analyses of agent steps (step_analysis.go): a model reading what a step
-- did, turn by turn with how long each took, beside its process's prompt as
-- the run's version had it, and saying how that prompt could change for
-- later runs to get there sooner, cheaper or more surely, with the prompt
-- rewritten, which a person may apply to the process on the board.
--
-- Each is kept with its step, the latest shown: going (active) in the
-- replica that started it, which owns it until it ends done or failed
-- (error), when it holds the summary, the findings as a JSON list and the
-- prompt rewritten, '' for none. based_on is the prompt it read; applied_at
-- and applied_by say when someone applied the rewrite, and who. The people
-- columns keep no key, as an analysis outlives who asked for it.

-- +goose Up
CREATE TABLE step_analyses (
  id BIGINT NOT NULL AUTO_INCREMENT,
  project_id BIGINT NOT NULL,
  run_id BIGINT NOT NULL,
  step_id BIGINT NOT NULL,
  status VARCHAR(16) NOT NULL,
  model VARCHAR(255) NOT NULL DEFAULT '',
  based_on MEDIUMTEXT NOT NULL,
  summary TEXT NOT NULL,
  findings JSON DEFAULT NULL,
  prompt MEDIUMTEXT NOT NULL,
  error TEXT NOT NULL,
  replica_id CHAR(32) DEFAULT NULL,
  created_by BIGINT DEFAULT NULL,
  created_at TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  finished_at TIMESTAMP(3) NULL DEFAULT NULL,
  applied_at TIMESTAMP(3) NULL DEFAULT NULL,
  applied_by BIGINT DEFAULT NULL,
  PRIMARY KEY (id),
  KEY step_analyses_step (step_id, id),
  KEY step_analyses_status (status),
  KEY step_analyses_run_project (run_id, project_id),
  KEY step_analyses_step_project (step_id, project_id),
  CONSTRAINT step_analyses_run_project FOREIGN KEY (run_id, project_id) REFERENCES runs (id, project_id) ON DELETE CASCADE,
  CONSTRAINT step_analyses_step_project FOREIGN KEY (step_id, project_id) REFERENCES run_steps (id, project_id) ON DELETE CASCADE
);

-- Going down loses every step's analyses; what was applied stays on the
-- processes it was applied to.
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

DROP TABLE step_analyses;
