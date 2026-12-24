package app

// restarterEnv marks a process started by an older version of the same command that waits for it (Windows). restartedEnv says that
// the command changed version by itself, so nobody may be looking. The first name is from when only watch did this: a watch of
// those versions starts this one with it.
const (
	restarterEnv = "GITSI_WATCH_RESTARTER"
	restartedEnv = "GITSI_RESTARTED"
)
