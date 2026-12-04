-- PP Office documents (PoC). The node is an ordinary file whose bytes are a
-- placeholder; the content lives in PP Office, and this row names it.
CREATE TABLE node_office_docs (
    node_id    UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    -- One document, one node: access to the document is the node's access.
    doc_id     TEXT NOT NULL UNIQUE,
    kind       TEXT NOT NULL CHECK (kind IN ('text', 'sheet')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Documents whose node is gone for good, waiting to be deleted in PP Office.
CREATE TABLE office_doc_deletions (
    doc_id          TEXT PRIMARY KEY,
    attempts        INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- A trigger, because a node row goes by many paths (purge, emptied trash,
-- retention, a deleted space) and most of them only as a cascade. Trashing a
-- node deletes no row and so queues nothing.
CREATE FUNCTION queue_office_doc_deletion() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO office_doc_deletions (doc_id) VALUES (OLD.doc_id) ON CONFLICT DO NOTHING;
    RETURN OLD;
END $$;

CREATE TRIGGER node_office_docs_deleted AFTER DELETE ON node_office_docs
    FOR EACH ROW EXECUTE FUNCTION queue_office_doc_deletion();
