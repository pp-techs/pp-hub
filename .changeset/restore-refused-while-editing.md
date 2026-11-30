---
"@pp-hub/release": patch
---

Restoring an older version of an office document is refused while someone has it open in the editor. Before, the restore dropped the editor session and cleared its lock; unsaved edits were lost and the editor reopened a stale backup copy. Close the editor, then restore.
