package clipboard

import (
	"errors"
	"net/url"
	"strings"
)

func parseFiles(data string) (Content, error) {
	c := Content{Kind: Files}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "file" || u.User != nil || (u.Host != "" && u.Host != "localhost") || !strings.HasPrefix(u.Path, "/") || strings.ContainsRune(u.Path, 0) {
			return Content{}, errors.New("expected local clipboard file URI")
		}
		c.Files = append(c.Files, u.Path)
	}
	if len(c.Files) == 0 {
		return Content{}, ErrEmpty
	}
	return c, nil
}
