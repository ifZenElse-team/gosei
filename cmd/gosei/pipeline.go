package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
)

// pipelineTemplates is the module of "gosei gen module --pipeline": work in
// the background, one job per item, with the table of the items and no
// routes.
const pipelineTemplates = "templates/pipelinemodule"

const (
	jobsPath     = corePath + "/jobs"
	jobqueuePath = dataPath + "/jobqueue"
)

// generatePipelineModule writes a pipeline module into the project at
// e.dir: internal/<name>, and the migration of its table in migrations/
// with a database. It registers the module in main.go when main.go has the
// queue of jobs it needs ("queue"); otherwise it says what to add by hand.
func generatePipelineModule(e env, u *ui, name, db string) error {
	if err := validateModuleName(name); err != nil {
		return err
	}
	modulePath, err := projectModulePath(e.dir)
	if err != nil {
		return err
	}
	if name == "auth" && projectAuth(e.dir) == authSession {
		return errors.New(`the module of own accounts is named "auth"; choose another name`)
	}
	target := filepath.Join(e.dir, "internal", name)
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("internal/%s already exists", name)
	}
	if db != dbNone {
		project, err := projectMigrations(e.dir, modulePath)
		if err != nil {
			return err
		}
		if !project {
			return fmt.Errorf("--pipeline writes the migration of its table into %s/ of the project, and the modules of this project carry their own; move them first, as described in %s", migrationsDir, movingGuide)
		}
	}

	data := templateData{App: path.Base(modulePath), Module: modulePath, Name: name, DB: db, Frontend: feNone, ProjectMigrations: true}
	if err := render(pipelineTemplates, target, data); err != nil {
		return err
	}
	u.done("Created internal/" + name + ", a pipeline: the job " + name + ".process, its handler, the storage of its items, tests")
	if db != dbNone {
		migration, err := writeModuleMigration(e.dir, pipelineTemplates, data)
		if err != nil {
			return err
		}
		u.done("Created " + migration + ", the migration of its table")
	}

	arg := "queue"
	if db != dbNone {
		arg = constructorArg(db) + ", queue"
	}
	if err := registerModule(filepath.Join(e.dir, "main.go"), modulePath, name, arg); err != nil {
		u.manual("main.go was not changed ("+err.Error()+"). The module runs its jobs on the queue of the application; add by hand:",
			pipelineManual(modulePath, name, db, arg)...)
		return nil
	}
	u.done("Registered it in main.go: " + name + ".New(" + arg + ")")
	return nil
}

// pipelineManual is what to add to main.go and config.go for a pipeline
// module when main.go has no queue of jobs: the queue gosei gives an
// application with its storage, registered after the modules.
func pipelineManual(modulePath, name, db, arg string) []string {
	queuePath, create, section := jobsPath, "queue := jobs.NewRunner(cfg.Jobs)", "Jobs jobs.RunnerConfig"
	if db != dbNone {
		queuePath, create, section = jobqueuePath, "queue := jobqueue.New(db, cfg.Jobs)", "Jobs jobqueue.Config"
	}
	return []string{
		"// main.go and config.go:",
		`import "` + queuePath + `"`,
		"",
		"// main.go:",
		`import "` + modulePath + "/internal/" + name + `"`,
		"",
		"// main.go, before the app.Use of the modules:",
		create,
		"",
		"// main.go, in the app.Use of the modules:",
		name + ".New(" + arg + "),",
		"",
		"// main.go, after the app.Use of the modules: the workers stop before them",
		"app.Use(queue)",
		"",
		"// config.go, in Config (then: gosei env --write):",
		section,
	}
}
