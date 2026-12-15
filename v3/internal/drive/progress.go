package drive

import "context"

type progressKey struct{}

// Progress receives the folders opened and files checked so far, and the path
// being looked at, relative to the source folder ("" is the source folder).
type Progress func(folders, files int, current string)

// WithProgress makes PlanDrive report its scan while it runs.
func WithProgress(ctx context.Context, report Progress) context.Context {
	return context.WithValue(ctx, progressKey{}, report)
}

func progressFrom(ctx context.Context) Progress {
	if report, ok := ctx.Value(progressKey{}).(Progress); ok && report != nil {
		return report
	}
	return func(int, int, string) {}
}
