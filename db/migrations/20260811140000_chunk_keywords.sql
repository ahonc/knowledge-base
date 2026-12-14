-- +micrate Up

-- Search aliases for notes, mirroring asset_keywords for graphics.
--
-- Until now aliases lived only on assets, which quietly meant a rebuttal could
-- only be found by a curated word if it happened to own a picture. That was
-- invisible while the only topic was climate (chart-heavy). It became a real
-- defect the moment climate-policy existed: 22 notes, zero graphics, so nothing
-- in that topic could rank in the keyword tier at all, and a loosely-related
-- chart borrowed from a shared note would outrank the note that actually
-- answered the question.
--
-- Same shape and same rules as asset_keywords: one row per alias, lowercased by
-- the repo layer, and deliberately NOT the tag registry — a tag answers "show me
-- everything related", an alias answers "find this one thing", and mixing them
-- would fill the tag cloud with entries like "zakaz aut spalinowych".
CREATE TABLE chunk_keywords (
  chunk_id bigint NOT NULL REFERENCES chunks(chunk_id) ON DELETE CASCADE,
  keyword  text NOT NULL,
  PRIMARY KEY (chunk_id, keyword)
);

CREATE INDEX chunk_keywords_keyword_idx ON chunk_keywords (keyword);

-- +micrate Down

DROP TABLE IF EXISTS chunk_keywords;
