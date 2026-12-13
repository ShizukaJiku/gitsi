//go:build !windows && !darwin

package clipboard

import "context"

func readSystemClipboard(ctx context.Context) (Content, error) {
	return readDesktop(ctx)
}

func writeSystemClipboard(ctx context.Context, c Content) error {
	return writeDesktop(ctx, c)
}
