package db_test

import (
	"testing"

	"randomtube/internal/db"
)

func TestCreateAndCheckAdminPassword(t *testing.T) {
	database := newTestDB(t)

	if err := db.CreateAdminUser(database, "admin", "secret"); err != nil {
		t.Fatalf("CreateAdminUser: %v", err)
	}

	ok, err := db.CheckAdminPassword(database, "admin", "secret")
	if err != nil {
		t.Fatalf("CheckAdminPassword: %v", err)
	}
	if !ok {
		t.Error("correct password should return true")
	}
}

func TestCheckAdminPassword_Wrong(t *testing.T) {
	database := newTestDB(t)
	if err := db.CreateAdminUser(database, "admin", "secret"); err != nil {
		t.Fatalf("CreateAdminUser: %v", err)
	}

	ok, _ := db.CheckAdminPassword(database, "admin", "wrong")
	if ok {
		t.Error("wrong password should return false")
	}
}

func TestCheckAdminPassword_UnknownUser(t *testing.T) {
	database := newTestDB(t)

	ok, err := db.CheckAdminPassword(database, "nobody", "pass")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Error("unknown user should return false")
	}
}

func TestCreateAdminUser_Upsert(t *testing.T) {
	database := newTestDB(t)
	if err := db.CreateAdminUser(database, "admin", "old"); err != nil {
		t.Fatalf("CreateAdminUser: %v", err)
	}
	if err := db.CreateAdminUser(database, "admin", "new"); err != nil {
		t.Fatalf("CreateAdminUser: %v", err)
	}

	ok, _ := db.CheckAdminPassword(database, "admin", "new")
	if !ok {
		t.Error("upserted password should work")
	}
	old, _ := db.CheckAdminPassword(database, "admin", "old")
	if old {
		t.Error("old password should no longer work after upsert")
	}
}

func TestImportJob_TitleAndRerun(t *testing.T) {
	database := newTestDB(t)

	jobID, err := db.CreateImportJob(database, "https://www.youtube.com/playlist?list=PL123", nil)
	if err != nil {
		t.Fatalf("CreateImportJob: %v", err)
	}

	if err := db.SetImportJobRunning(database, jobID); err != nil {
		t.Fatalf("SetImportJobRunning: %v", err)
	}
	if err := db.UpdateImportJobTitle(database, jobID, "My Playlist"); err != nil {
		t.Fatalf("UpdateImportJobTitle: %v", err)
	}
	if err := db.UpdateImportJobProgress(database, jobID, 10, 10); err != nil {
		t.Fatalf("UpdateImportJobProgress: %v", err)
	}
	if err := db.FinishImportJob(database, jobID, "some error"); err != nil {
		t.Fatalf("FinishImportJob: %v", err)
	}

	job, err := db.GetImportJob(database, jobID)
	if err != nil || job == nil {
		t.Fatalf("GetImportJob: %v", err)
	}
	if job.Title != "My Playlist" {
		t.Errorf("Title = %q, want %q", job.Title, "My Playlist")
	}
	if job.Status != "error" || job.Error != "some error" {
		t.Errorf("unexpected status/error: %+v", job)
	}

	// Re-running should reset status, progress, and error while keeping title
	if err := db.SetImportJobRunning(database, jobID); err != nil {
		t.Fatalf("SetImportJobRunning (rerun): %v", err)
	}
	job, err = db.GetImportJob(database, jobID)
	if err != nil || job == nil {
		t.Fatalf("GetImportJob after rerun: %v", err)
	}
	if job.Status != "running" {
		t.Errorf("Status = %q, want running", job.Status)
	}
	if job.Total != 0 || job.Imported != 0 || job.Error != "" {
		t.Errorf("expected progress and error reset on rerun, got total=%d imported=%d error=%q", job.Total, job.Imported, job.Error)
	}
	if job.Title != "My Playlist" {
		t.Errorf("Title should be preserved when rerun starts, got %q", job.Title)
	}
}

func TestListImportJobsPage(t *testing.T) {
	database := newTestDB(t)
	for i := 0; i < 55; i++ {
		if _, err := db.CreateImportJob(database, "https://www.youtube.com/@x", nil); err != nil {
			t.Fatalf("CreateImportJob: %v", err)
		}
	}

	n, err := db.CountImportJobs(database)
	if err != nil || n != 55 {
		t.Fatalf("CountImportJobs = %d, %v; want 55", n, err)
	}

	p1, err := db.ListImportJobsPage(database, 1, 50)
	if err != nil {
		t.Fatalf("ListImportJobsPage(1): %v", err)
	}
	if len(p1) != 50 || p1[0].ID != 55 {
		t.Errorf("page 1: len=%d first=%d; want 50, 55", len(p1), p1[0].ID)
	}

	p2, err := db.ListImportJobsPage(database, 2, 50)
	if err != nil {
		t.Fatalf("ListImportJobsPage(2): %v", err)
	}
	if len(p2) != 5 || p2[0].ID != 5 || p2[4].ID != 1 {
		t.Errorf("page 2: len=%d; want 5 jobs with IDs 5..1", len(p2))
	}
}
