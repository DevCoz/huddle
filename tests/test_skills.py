"""Shared skills: links for Claude Code, copies for agy, hands off what herd did not write."""

import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from herd import paths, skills  # noqa: E402


def write_skill(folder, name, body="text"):
    os.makedirs(folder, exist_ok=True)
    with open(os.path.join(folder, "SKILL.md"), "w", encoding="utf-8") as handle:
        handle.write(f"---\nname: {name}\ndescription: x\n---\n{body}\n")


class Sync(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.saved = (skills.SOURCE, skills.LINKED, skills.COPIED, skills.READERS, paths.CONFIG_DIR)
        skills.SOURCE = os.path.join(self.root, "agents")
        skills.LINKED = {"Claude Code": os.path.join(self.root, "claude")}
        skills.COPIED = {"agy": os.path.join(self.root, "agy")}
        skills.READERS = {"Codex": os.path.join(self.root, "codex")}
        paths.CONFIG_DIR = os.path.join(self.root, "config")
        for name in ("herd", "docs"):
            write_skill(os.path.join(skills.SOURCE, name), name)
        self.claude = lambda name: os.path.join(self.root, "claude", name)
        self.agy = lambda name: os.path.join(self.root, "agy", name)

    def tearDown(self):
        skills.SOURCE, skills.LINKED, skills.COPIED, skills.READERS, paths.CONFIG_DIR = self.saved

    def test_fresh_sync_links_and_copies_then_settles(self):
        skills.sync()
        self.assertTrue(os.path.islink(self.claude("herd")))
        self.assertTrue(os.path.isdir(self.agy("docs")) and not os.path.islink(self.agy("docs")))
        self.assertEqual(skills.plan(), ([], []))

    def test_a_changed_source_refreshes_herds_copy_only(self):
        skills.sync()
        write_skill(os.path.join(skills.SOURCE, "docs"), "docs", "new text")
        write_skill(self.agy("herd"), "herd", "edited by hand")
        write_skill(os.path.join(skills.SOURCE, "herd"), "herd", "new herd")
        done, notes = skills.sync()
        self.assertEqual(len(done), 1)
        self.assertIn("new text", open(os.path.join(self.agy("docs"), "SKILL.md")).read())
        self.assertIn("edited by hand", open(os.path.join(self.agy("herd"), "SKILL.md")).read())
        self.assertTrue(any("left alone" in n for n in notes))

    def test_identical_own_copy_becomes_a_link_a_different_one_stays(self):
        write_skill(self.claude("herd"), "herd")
        write_skill(self.claude("docs"), "docs", "someone else's docs")
        skills.sync()
        self.assertTrue(os.path.islink(self.claude("herd")))
        self.assertFalse(os.path.islink(self.claude("docs")))

    def test_agy_symlink_is_replaced_by_a_copy(self):
        os.makedirs(os.path.join(self.root, "agy"))
        os.symlink(os.path.join(skills.SOURCE, "herd"), self.agy("herd"))
        skills.sync()
        self.assertFalse(os.path.islink(self.agy("herd")))
        self.assertTrue(os.path.isfile(os.path.join(self.agy("herd"), "SKILL.md")))

    def test_removed_source_removes_links_and_unedited_copies(self):
        skills.sync()
        import shutil
        shutil.rmtree(os.path.join(skills.SOURCE, "docs"))
        skills.sync()
        self.assertFalse(os.path.lexists(self.claude("docs")))
        self.assertFalse(os.path.exists(self.agy("docs")))
        self.assertTrue(os.path.islink(self.claude("herd")))

    def test_caches_are_not_copied_and_do_not_count_as_changes(self):
        skills.sync()
        cache = os.path.join(skills.SOURCE, "docs", "__pycache__")
        os.makedirs(cache)
        open(os.path.join(cache, "x.pyc"), "w").close()
        self.assertEqual(skills.plan(), ([], []))

    def test_duplicates_in_a_reader_folder_are_reported(self):
        write_skill(os.path.join(self.root, "codex", "docs"), "docs")
        _actions, notes = skills.plan()
        self.assertTrue(any("duplicates" in n for n in notes))


if __name__ == "__main__":
    unittest.main()
