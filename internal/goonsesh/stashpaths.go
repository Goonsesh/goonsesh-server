package goonsesh

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A library that comes from another computer names its folders as that computer does: "/data" in a
// NAS's container is "Z:\Videos" here. The copy of the database is told the new names before it is
// used. A scan would find the videos again by their fingerprints, but only after reading every one
// of them over the network, and it looked to members as if their library was being tagged anew.

// stashPathInside: the part of `file` below `folder`, both as another computer writes them (with its
// slashes). ok is false when file is not in folder.
func stashPathInside(file, folder string) (rest string, ok bool) {
	windows := isWindowsPath(folder)
	tidy := func(p string) string {
		if windows {
			p = strings.ReplaceAll(p, "\\", "/")
		}
		if trimmed := strings.TrimRight(p, "/"); trimmed != "" {
			return trimmed
		}
		return "/"
	}
	file, folder = tidy(file), tidy(folder)
	same := func(a, b string) bool {
		if windows {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	if same(file, folder) {
		return "", true
	}
	if !strings.HasSuffix(folder, "/") {
		folder += "/"
	}
	if len(file) > len(folder) && same(file[:len(folder)], folder) {
		return file[len(folder):], true
	}
	return "", false
}

// isWindowsPath: "C:\Videos", "C:/Videos", "\\nas\videos".
func isWindowsPath(p string) bool {
	return strings.HasPrefix(p, `\\`) || len(p) >= 2 && p[1] == ':' && (p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z')
}

// SamplesIn counts how many of a few files of the Stash folder `folder` lie below `here` on this
// computer, and how many were looked for.
func SamplesIn(here, folder string, samples []string) (found, of int) {
	for _, sample := range samples {
		rest, ok := stashPathInside(sample, folder)
		if !ok || rest == "" {
			continue
		}
		of++
		if _, err := os.Stat(filepath.Join(here, filepath.FromSlash(rest))); err == nil {
			found++
		}
	}
	return found, of
}

// PlaceBeside says where the library's folder `other` should be on this computer, now that `folder` is
// known to be at `here`: a NAS with "/data/movies" and "/data/clips" is usually one drive. It is ""
// when the two names say nothing about it.
func PlaceBeside(folder, here, other string) string {
	root := folder
	if isWindowsPath(root) {
		root = strings.ReplaceAll(root, "\\", "/")
	}
	root = strings.TrimRight(root, "/")
	for {
		cut := strings.LastIndex(root, "/")
		name := filepath.Base(here)
		if cut < 0 || root[cut+1:] == "" || !strings.EqualFold(root[cut+1:], name) {
			break
		}
		root, here = root[:cut], filepath.Dir(here)
	}
	if root == "" {
		root = "/"
	}
	rest, ok := stashPathInside(other, root)
	if !ok || rest == "" {
		return ""
	}
	return filepath.Join(here, filepath.FromSlash(rest))
}

// Samples are a few video files of one of the library's folders, as the library names them.
func (s *StashInstall) Samples(ctx context.Context, folder string) []string {
	if s.Remote != nil {
		return s.Remote.samples(ctx, folder)
	}
	if s.DatabaseFile == "" {
		return nil
	}
	db, err := sql.Open("sqlite3ex", "file:"+s.DatabaseFile+"?mode=ro")
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT folders.path, files.basename FROM video_files
		JOIN files ON files.id = video_files.file_id JOIN folders ON folders.id = files.parent_folder_id
		WHERE files.zip_file_id IS NULL AND (folders.path = ? OR substr(folders.path, 1, ?) = ?)
		ORDER BY random() LIMIT 20`, folder, len([]rune(folder)), folder)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var files []string
	for rows.Next() {
		var dir, name string
		if rows.Scan(&dir, &name) != nil {
			continue
		}
		slash := "/"
		if isWindowsPath(dir) {
			slash = `\`
		}
		files = append(files, strings.TrimRight(dir, `/\`)+slash+name)
	}
	return files
}

// MoveFolders tells a copied database where its folders are on this computer: every folder below a
// key of `moved` is renamed to lie below its value. Videos keep their rows, so nothing is read again.
// It answers how many folders were renamed. A database from before folders had a table of their own
// (Stash 0.16 and older) is left as it is: the scan then finds its files by their fingerprints.
func MoveFolders(database string, moved map[string]string) (int, error) {
	type place struct{ from, to string }
	var places []place
	for from, to := range moved {
		if strings.TrimSpace(to) != "" && from != to {
			places = append(places, place{from, filepath.Clean(to)})
		}
	}
	if len(places) == 0 {
		return 0, nil
	}
	// A folder inside another one goes by its own place.
	sort.Slice(places, func(i, j int) bool { return len(places[i].from) > len(places[j].from) })

	db, err := sql.Open("sqlite3ex", "file:"+database+"?_busy_timeout=5000")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	columns, err := tableColumns(db, "folders")
	if err != nil || !columns["path"] {
		return 0, err
	}
	rows, err := db.Query("SELECT id, path FROM folders")
	if err != nil {
		return 0, err
	}
	renamed := map[int]string{}
	taken := map[string]int{}
	for rows.Next() {
		var id int
		var old string
		if err := rows.Scan(&id, &old); err != nil {
			rows.Close()
			return 0, err
		}
		taken[old] = id
		for _, p := range places {
			if rest, ok := stashPathInside(old, p.from); ok {
				renamed[id] = filepath.Join(p.to, filepath.FromSlash(rest))
				break
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// Two folders cannot have one path: a row that keeps its name where another is moving to is an
	// old one of this same computer. It is left out of the move, and the scan sorts the two out.
	for id, to := range renamed {
		if other, there := taken[to]; there && other != id {
			if _, leaves := renamed[other]; !leaves {
				delete(renamed, id)
			}
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	// Out of each other's way first: paths are unique, and one folder may take another's old name.
	// The same for the names within a parent, where this Stash keeps those.
	for id := range renamed {
		if _, err := tx.Exec("UPDATE folders SET path = ? WHERE id = ?", fmt.Sprintf("\x00moving/%d", id), id); err != nil {
			return 0, err
		}
	}
	for id, to := range renamed {
		if _, err := tx.Exec("UPDATE folders SET path = ? WHERE id = ?", to, id); err != nil {
			return 0, err
		}
	}
	if columns["basename"] {
		for _, p := range places {
			if _, err := tx.Exec("UPDATE folders SET basename = ? WHERE path = ?", filepath.Base(p.to), p.to); err != nil {
				return 0, err
			}
		}
	}
	// What was above a library folder on the other computer is not above it here.
	for _, p := range places {
		if _, err := tx.Exec(`UPDATE folders SET parent_folder_id = NULL WHERE path = ? AND parent_folder_id IN
			(SELECT id FROM folders WHERE path != ?)`, p.to, filepath.Dir(p.to)); err != nil {
			return 0, err
		}
	}
	return len(renamed), tx.Commit()
}

func tableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
