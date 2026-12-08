-- What the morning ticket refresh last wrote to a task: its title, and the ticket text at the end of
-- its notes. The records sit apart from tasks because undo restores a whole task row, which would
-- restore an old record with it. An empty notes means no ticket text at the end of the notes.
CREATE TABLE ticket_records (
    task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
    title TEXT NOT NULL,
    notes TEXT NOT NULL
);
