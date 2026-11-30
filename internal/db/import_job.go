package db

import (
	"database/sql"
	"fmt"
)

type ImportJob struct {
	ID         int64
	URL        string
	Title      string
	CategoryID sql.NullInt64
	Status     string
	Total      int
	Imported   int
	Error      string
	CreatedAt  string
	UpdatedAt  string
}

func CreateImportJob(db *sql.DB, url string, categoryID *int64) (int64, error) {
	var res sql.Result
	var err error
	if categoryID != nil {
		res, err = db.Exec(
			`INSERT INTO import_jobs (url, category_id) VALUES (?, ?)`,
			url, *categoryID,
		)
	} else {
		res, err = db.Exec(`INSERT INTO import_jobs (url) VALUES (?)`, url)
	}
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func GetImportJob(db *sql.DB, id int64) (*ImportJob, error) {
	var j ImportJob
	err := db.QueryRow(
		`SELECT id, url, title, category_id, status, total, imported, error, created_at, updated_at
		 FROM import_jobs WHERE id = ?`, id,
	).Scan(&j.ID, &j.URL, &j.Title, &j.CategoryID, &j.Status, &j.Total, &j.Imported,
		&j.Error, &j.CreatedAt, &j.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &j, err
}

func ListImportJobs(db *sql.DB) ([]ImportJob, error) {
	return ListImportJobsPage(db, 1, 50)
}

// CountImportJobs returns the total number of import jobs.
func CountImportJobs(db *sql.DB) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM import_jobs`).Scan(&n)
	return n, err
}

// ListImportJobsPage returns one page of import jobs, newest first.
func ListImportJobsPage(db *sql.DB, page, perPage int) ([]ImportJob, error) {
	if perPage <= 0 {
		perPage = 50
	}
	if page <= 0 {
		page = 1
	}
	rows, err := db.Query(
		`SELECT id, url, title, category_id, status, total, imported, error, created_at, updated_at
		 FROM import_jobs ORDER BY id DESC LIMIT ? OFFSET ?`,
		perPage, (page-1)*perPage,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var jobs []ImportJob
	for rows.Next() {
		var j ImportJob
		if err := rows.Scan(&j.ID, &j.URL, &j.Title, &j.CategoryID, &j.Status, &j.Total,
			&j.Imported, &j.Error, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func UpdateImportJobTitle(db *sql.DB, id int64, title string) error {
	_, err := db.Exec(
		`UPDATE import_jobs SET title = ?, updated_at = datetime('now') WHERE id = ?`,
		title, id,
	)
	return err
}

func UpdateImportJobProgress(db *sql.DB, id int64, total, imported int) error {
	_, err := db.Exec(
		`UPDATE import_jobs SET total = ?, imported = ?, updated_at = datetime('now') WHERE id = ?`,
		total, imported, id,
	)
	return err
}

func FinishImportJob(db *sql.DB, id int64, errMsg string) error {
	status := "done"
	if errMsg != "" {
		status = "error"
	}
	_, err := db.Exec(
		`UPDATE import_jobs SET status = ?, error = ?, updated_at = datetime('now') WHERE id = ?`,
		status, errMsg, id,
	)
	return err
}

func SetImportJobRunning(db *sql.DB, id int64) error {
	_, err := db.Exec(
		`UPDATE import_jobs SET status = 'running', total = 0, imported = 0, error = '', updated_at = datetime('now') WHERE id = ?`, id,
	)
	return err
}

func ImportJobProgress(j *ImportJob) string {
	if j.Total == 0 {
		return fmt.Sprintf("%d", j.Imported)
	}
	return fmt.Sprintf("%d / %d", j.Imported, j.Total)
}
