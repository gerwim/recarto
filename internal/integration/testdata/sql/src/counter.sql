CREATE TABLE readings ( --# def table readings
    id INTEGER PRIMARY KEY,
    amount INTEGER NOT NULL
);

CREATE TABLE "labels" ( --# def table labels
    reading_id INTEGER REFERENCES readings(id), --# ref readings; link labels -> readings
    title TEXT NOT NULL
);

CREATE INDEX lookup_title ON "labels"(title); --# def index lookup_title; ref labels; link lookup_title -> labels

CREATE VIEW report AS --# def view report
    SELECT r.amount, l.title
    FROM readings AS r --# ref readings; link report -> readings
    JOIN "labels" AS l ON r.id = l.reading_id; --# ref labels; link report -> labels

INSERT INTO readings VALUES (1, 3); --# ref readings
INSERT INTO "labels" VALUES (1, 'sample'); --# ref labels
SELECT amount FROM report; --# ref report
