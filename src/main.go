package main

import (
	"fmt"
	"os"

	"mydb/src/catalog"
	"mydb/src/executor"
	"mydb/src/recovery"
	"mydb/src/repl"
	"mydb/src/storageLayer"
	"mydb/src/wal"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	dm, err := storageLayer.OpenDiskManager("data.db")
	if err != nil {
		return err
	}
	defer dm.Close()

	log, err := wal.Open("data.wal")
	if err != nil {
		return err
	}
	defer log.Close()

	bm, err := storageLayer.NewBufferManager(10, dm)
	if err != nil {
		return err
	}
	bm.SetLog(log)
	defer bm.FlushAll()

	// replay the log before anything reads pages
	redone, err := recovery.Recover(bm, log)
	if err != nil {
		return err
	}
	if redone > 0 {
		fmt.Printf("recovery: redid %d change(s) from the log\n", redone)
	}

	cat, err := catalog.OpenCatalog(bm, dm)
	if err != nil {
		return err
	}

	return repl.NewRepl(executor.NewExecutor(cat, log), os.Stdin, os.Stdout).Run()
}
