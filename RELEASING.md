# Releasing the kit

A release of the kit is a GitHub release whose tag, `vX.Y.Z`, points at a
squash-merge commit on `main`. GitHub signs every squash-merge commit, so the
release points at a signed commit, and no maintainer's own key is needed. The
release is cut with the GitHub CLI, never by pushing a tag from a laptop.

1. The pull request that makes the release raises `KIT_TOOLS` in
   `.github/workflows/app-ci.yml` and `.github/workflows/app-mutation.yml` to
   the new version, and raises `MIN_KIT` only when every app must move. Its
   title begins with the version, such as `v0.17.0: tenancy`.
2. Before the merge, run `.github/scripts/release-guard.sh vX.Y.Z`, which
   confirms that the workflow runs the tools at the new version.
3. Once the pull request is reviewed and its checks pass, squash-merge it.
   No other pull request to the kit merges in between.
4. Cut the release on the merge commit, with notes in the style of the
   earlier releases (what changed, what an app author must do, and the
   reviewer's tests):

   ```sh
   gh release create vX.Y.Z --target <merge commit> --title "vX.Y.Z" --notes-file notes.md
   ```

5. The release guard runs on the new tag. If it fails, the next patch release
   corrects the workflow; a published tag is never moved or deleted.

Apps take patch releases automatically through Renovate, and a person merges
each minor or major release.
