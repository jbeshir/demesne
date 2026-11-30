package codereview

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChangedFiles(t *testing.T) {
	diff := `diff --git a/pkg/a.go b/pkg/a.go
index 1..2 100644
--- a/pkg/a.go
+++ b/pkg/a.go
@@ -1,2 +1,2 @@
-old
++++ b/not-a-header.go
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-bye
diff --git a/old.go b/new.go
similarity index 100%
rename from old.go
rename to new.go
diff --git a/img.png b/img.png
Binary files a/img.png and b/img.png differ
diff --git "a/sp ace.go" "b/sp ace.go"
--- "a/sp ace.go"
+++ "b/sp ace.go"
@@ -1 +1 @@
-x
+y
`
	assert.Equal(t, []string{"pkg/a.go", "gone.txt", "new.go", "img.png", "sp ace.go"}, changedFiles([]byte(diff)))
}

func TestChangedFiles_Empty(t *testing.T) {
	assert.Nil(t, changedFiles(nil))
}
