-- 平台页码只用于恢复未完成的扫描；它不是原事件的幂等键或连续补收位置。
CREATE TABLE source_pages (
 source TEXT NOT NULL,
 repository TEXT NOT NULL,
 feed TEXT NOT NULL,
 page INTEGER NOT NULL CHECK(page>0),
 revision INTEGER NOT NULL CHECK(revision>0),
 PRIMARY KEY(source,repository,feed)
) STRICT;
-- 升级前的条目没有独立的未尝试证明。只有本版本新入队才明确从 0 开始。
ALTER TABLE outbox ADD COLUMN attempted INTEGER NOT NULL DEFAULT 1 CHECK(attempted IN (0,1));
