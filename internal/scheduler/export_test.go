package scheduler

// Processed is the number of asynchronous events (timer fires, attempt results) s has finished.
func Processed(s Scheduler) int64 { return s.(*Local).processed.Load() }
