"""Offline release regression tests. No cloud credentials, network or clusters.

Run: PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s ci/sps-scripts -v
"""

import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile

from release_api import ensure_release, ensure_repository_release, ensure_tag, main as release_main
from release_test_support import FakeAPI, ReleaseShellTest, SCRIPTS, VERSION, bom
from publish_olm import bundle_files, publish, verify_catalog_files


class TagReleaseTest(unittest.TestCase):
    def test_charts_release_creates_draft_uploads_chart_and_resumes(self):
        repo = "/repos/instana/instana-agent-charts"
        release, assets, writes = None, [], []
        api = FakeAPI()

        def pages(path):
            if path == f"{repo}/releases":
                return [release] if release else []
            self.assertEqual(path, f"{repo}/releases/1/assets")
            return assets

        def request(path, data=None, **kwargs):
            nonlocal release
            if data is not None:
                writes.append((path, data))
            if path == f"{repo}/releases/tags/{VERSION}":
                return release
            if path == f"{repo}/releases":
                self.assertEqual(data, {
                    "tag_name": VERSION, "target_commitish": bom()["sources"]["charts-sha"],
                    "name": VERSION, "draft": True, "prerelease": False, "generate_release_notes": True,
                })
                release = dict(data, id=1, html_url="https://github.ibm.com/fixture/release",
                               upload_url="https://github.ibm.com/fixture/uploads{?name,label}")
                return release
            if path.startswith("https://github.ibm.com/fixture/uploads?"):
                self.assertTrue(release["draft"])
                self.assertEqual(path.rsplit("?", 1)[1], f"name=instana-agent-{VERSION}.tgz")
                self.assertEqual(data, b"frozen public chart")
                assets.append({"name": f"instana-agent-{VERSION}.tgz", "state": "uploaded",
                               "url": "https://github.ibm.com/fixture/asset"})
                return {}
            if path == f"{repo}/releases/1":
                self.assertEqual(kwargs["method"], "PATCH")
                self.assertEqual(len(assets), 1)
                release.update(data)
                return release
            self.assertEqual(path, "https://github.ibm.com/fixture/asset")
            self.assertTrue(kwargs["raw"])
            return b"frozen public chart"

        api.pages, api.request = pages, request
        with tempfile.TemporaryDirectory() as tmp:
            chart = Path(tmp) / f"instana-agent-{VERSION}.tgz"
            chart.write_bytes(b"frozen public chart")
            args = (api, "instana/instana-agent-charts", VERSION, bom()["sources"]["charts-sha"], [chart])
            ensure_repository_release(*args)
            self.assertFalse(release["draft"])
            self.assertEqual(len(writes), 3)
            writes.clear()
            ensure_repository_release(*args)
            self.assertEqual(writes, [])
            chart.write_bytes(b"conflicting chart")
            with self.assertRaisesRegex(ValueError, "Conflicting release asset"):
                ensure_repository_release(*args)
            self.assertEqual(writes, [])

    def test_charts_release_command_uses_enterprise_client_and_frozen_charts_sha(self):
        with tempfile.TemporaryDirectory() as tmp:
            selected = Path(tmp) / "bom.json"
            selected.write_text(json.dumps(bom()))
            public, enterprise = FakeAPI(), FakeAPI()
            with patch("release_api.GitHub", side_effect=[public, enterprise]) as client, \
                    patch("release_api.ensure_repository_release") as publish_release, \
                    patch.dict("os.environ", {"GH_TOKEN": "public-token", "GHE_TOKEN": "enterprise-token"}), \
                    patch("sys.argv", ["release_api.py", "charts-release", str(selected), "chart.tgz"]):
                release_main()
                self.assertEqual(client.call_args_list[1].args,
                                 ("https://github.ibm.com/api/v3", "enterprise-token"))
                publish_release.assert_called_once_with(
                    enterprise, "instana/instana-agent-charts", VERSION,
                    bom()["sources"]["charts-sha"], ["chart.tgz"])

    def test_existing_tag_is_noop_but_conflict_rejected(self):
        api = FakeAPI()
        api.request = lambda *args, **kwargs: {"object": {"type": "commit", "sha": "a" * 40}}
        ensure_tag(api, "instana/operator", "v2.2.24", "a" * 40)
        with self.assertRaises(ValueError):
            ensure_tag(api, "instana/operator", "v2.2.24", "b" * 40)


    def test_annotated_tag_is_peeled(self):
        api = FakeAPI()
        replies = iter([{"object": {"type": "tag", "sha": "tag-object"}},
                        {"object": {"type": "commit", "sha": "a" * 40}}])
        api.request = lambda *args, **kwargs: next(replies)
        ensure_tag(api, "instana/operator", "v2.2.24", "a" * 40)


    def test_draft_release_resumes_and_rejects_conflicting_asset(self):
        with tempfile.TemporaryDirectory() as tmp:
            file = Path(tmp) / "operator.yaml"
            file.write_bytes(b"approved bytes")
            api = FakeAPI()
            calls = []
            def request(path, data=None, **kwargs):
                self.assertNotEqual(kwargs.get("method"), "DELETE")
                calls.append((path, data))
                if kwargs.get("raw"):
                    return b"approved bytes"
                return {"id": 1, "draft": True, "html_url": "https://fixture.invalid/release"}
            api.request = request
            api.pages = lambda path: [{"name": file.name, "url": "https://fixture.invalid/asset",
                                       "state": "uploaded"}]
            ensure_release(api, bom(), [file])
            self.assertEqual(calls[-1][1], {"draft": False})
            self.assertEqual(sum(1 for _, data in calls if isinstance(data, bytes)), 0)
            file.write_bytes(b"conflict")
            with self.assertRaises(ValueError):
                ensure_release(api, bom(), [file])


    def test_draft_hidden_from_tag_endpoint_is_found_by_listing(self):
        draft = {"id": 1, "draft": True, "tag_name": f"v{VERSION}",
                 "html_url": "https://fixture.invalid/draft"}
        api, writes = FakeAPI(), []
        api.pages = lambda path: [draft] if path.endswith("/releases") else []
        def request(path, data=None, **kwargs):
            if data is not None:
                writes.append((path, data))
            return None
        api.request = request
        ensure_release(api, bom(), [])
        self.assertEqual(writes, [("/repos/instana/instana-agent-operator/releases/1", {"draft": False})])


    def test_missing_draft_asset_is_uploaded_before_publication(self):
        api = FakeAPI()
        draft = {
            "id": 1,
            "draft": True,
            "html_url": "https://fixture.invalid/release",
            "upload_url": "https://fixture.invalid/assets{?name,label}",
        }
        writes = []

        def request(path, data=None, **kwargs):
            if data is not None:
                writes.append((path, data, kwargs))
            return draft

        api.request = request
        with tempfile.TemporaryDirectory() as tmp:
            asset = Path(tmp) / "operator manifest.yaml"
            asset.write_bytes(b"approved bytes")
            ensure_release(api, bom(), [asset])

        self.assertEqual(writes, [
            ("https://fixture.invalid/assets?name=operator%20manifest.yaml", b"approved bytes",
             {"content_type": "application/octet-stream"}),
            ("/repos/instana/instana-agent-operator/releases/1", {"draft": False}, {"method": "PATCH"}),
        ])


    def test_published_release_with_missing_asset_requires_manual_recovery(self):
        api = FakeAPI()
        api.request = lambda *args, **kwargs: {"id": 1, "draft": False}
        with self.assertRaisesRegex(ValueError, "manual recovery required"):
            ensure_release(api, bom(), ["operator.yaml"])


    def test_incomplete_draft_asset_is_replaced_and_rerun_is_read_only(self):
        release = {
            "id": 1,
            "draft": True,
            "html_url": "https://fixture.invalid/release",
            "upload_url": "https://fixture.invalid/uploads{?name,label}",
        }
        asset_url = "https://fixture.invalid/asset"
        assets = [{"name": "operator.yaml", "url": asset_url, "state": "starter"}]
        writes = []
        api = FakeAPI()
        api.pages = lambda path: assets

        def request(path, data=None, **kwargs):
            method = kwargs.get("method")
            if method == "DELETE":
                self.assertEqual(path, asset_url)
                writes.append("delete")
                assets.clear()
            elif isinstance(data, bytes):
                self.assertEqual(path, "https://fixture.invalid/uploads?name=operator.yaml")
                self.assertEqual(data, b"approved bytes")
                self.assertFalse(assets)
                writes.append("upload")
                assets.append({"name": "operator.yaml", "url": asset_url, "state": "uploaded"})
            elif method == "PATCH":
                self.assertEqual(assets[0]["state"], "uploaded")
                writes.append("publish")
                release.update(data)
            elif kwargs.get("raw"):
                return b"approved bytes"
            return release

        api.request = request
        with tempfile.TemporaryDirectory() as tmp:
            file = Path(tmp) / "operator.yaml"
            file.write_bytes(b"approved bytes")
            ensure_release(api, bom(), [file])
            self.assertEqual(writes, ["delete", "upload", "publish"])
            writes.clear()
            ensure_release(api, bom(), [file])
            self.assertEqual(writes, [])


    def test_incomplete_asset_recovery_failure_never_publishes_release(self):
        for failure in ("delete", "upload"):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory() as tmp:
                file = Path(tmp) / "operator.yaml"
                file.write_bytes(b"approved bytes")
                release = {"id": 1, "draft": True, "upload_url": "https://fixture.invalid/uploads{?name}"}
                asset = {"name": file.name, "url": "https://fixture.invalid/asset", "state": "starter"}
                api = FakeAPI()
                api.pages = lambda path: [asset]
                writes = []

                def request(path, data=None, **kwargs):
                    if kwargs.get("method") == "DELETE":
                        writes.append("delete")
                        if failure == "delete":
                            raise RuntimeError("delete failed")
                    elif isinstance(data, bytes):
                        writes.append("upload")
                        raise RuntimeError("upload failed")
                    elif kwargs.get("method") == "PATCH":
                        self.fail("Failed asset recovery must not publish the release")
                    return release

                api.request = request
                with self.assertRaisesRegex(RuntimeError, f"{failure} failed"):
                    ensure_release(api, bom(), [file])
                self.assertEqual(writes, ["delete"] if failure == "delete" else ["delete", "upload"])


    def test_incomplete_published_asset_is_never_deleted(self):
        api = FakeAPI()
        api.pages = lambda path: [{"name": "operator.yaml", "state": "starter"}]

        def request(path, data=None, **kwargs):
            self.assertIsNone(data)
            self.assertNotIn("method", kwargs)
            self.assertFalse(kwargs.get("raw"))
            return {"id": 1, "draft": False}

        api.request = request
        with self.assertRaisesRegex(ValueError, "manual recovery required"):
            ensure_release(api, bom(), ["operator.yaml"])


class CatalogTest(unittest.TestCase):
    def test_new_catalog_commits_preserve_legacy_identity_and_signoff(self):
        commits = []
        api = FakeAPI()
        api.pages = lambda path: []

        def request(path, data=None, **kwargs):
            if data is not None:
                if path.endswith("/git/commits"):
                    commits.append(data)
                return {"sha": "created", "html_url": "https://fixture.invalid/pr"}
            if "/git/ref/heads/" in path:
                return None if kwargs.get("missing") else {"object": {"sha": "base"}}
            if "/git/commits/" in path:
                return {"tree": {"sha": "base-tree"}}
            return {"default_branch": "main"}

        api.request = request
        with patch("publish_olm.bundle_files", return_value={"fixture": "approved"}), \
                patch("publish_olm.catalog_files", return_value={}):
            self.assertEqual(len(publish(api, bom(), "unused.zip", "instana")), 3)

        self.assertEqual(len(commits), 3)
        for commit in commits:
            with self.subTest(message=commit["message"]):
                identity = {"name": "instanacd", "email": "instanacd@instana.com"}
                self.assertEqual(commit["author"], identity)
                self.assertEqual(commit["committer"], identity)
                self.assertTrue(commit["message"].endswith(
                    "\n\nSigned-off-by: instanacd <instanacd@instana.com>"))

    def test_existing_branch_creates_pr_once_then_resumes(self):
        prs, writes = {}, []
        class API:
            def pages(self, path):
                return prs.get(path.split("/pulls")[0], [])

            def request(self, path, data=None, **kwargs):
                if data is not None:
                    writes.append(path)
                    pr = {"html_url": "https://fixture.invalid" + path, "state": "open"}
                    prs[path.split("/pulls")[0]] = [pr]
                    return pr
                if "/git/ref/" in path:
                    return {"object": {"sha": "existing-branch"}}
                return {"default_branch": "main"}
        with patch("publish_olm.bundle_files", return_value={"fixture": "approved"}), \
                patch("publish_olm.verify_catalog_files") as verify:
            first = publish(API(), bom(), "unused.zip", "instana")
            second = publish(API(), bom(), "unused.zip", "instana")
        self.assertEqual(first, second)
        self.assertEqual(len(writes), 3)
        self.assertEqual(verify.call_count, 6)


    def test_matching_merged_pr_does_not_recreate_deleted_branch(self):
        api = FakeAPI()
        api.pages = lambda path: [{"merged_at": "2026-11-02", "merge_commit_sha": "merged",
                                   "html_url": "https://fixture.invalid/merged"}]
        api.request = lambda *args, **kwargs: self.fail("Merged PR must not recreate a branch")
        with patch("publish_olm.bundle_files", return_value={"fixture": "approved"}), \
                patch("publish_olm.verify_catalog_files") as verify:
            self.assertEqual(len(publish(api, bom(), "unused.zip", "instana")), 3)
        self.assertEqual(verify.call_count, 3)


    def test_conflicting_catalog_bytes_are_not_overwritten(self):
        import base64
        api = FakeAPI()
        api.request = lambda *args, **kwargs: {"content": base64.b64encode(b"old bytes").decode()}
        with patch("publish_olm.catalog_files", return_value={"fixture": {"sha": "existing"}}):
            with self.assertRaises(ValueError):
                verify_catalog_files(api, "/repo", "commit", "", {"fixture": "different bytes"})


class ShellTest(ReleaseShellTest):
    def test_artifact_checks_stop_before_any_publication(self):
        (self.workspace / "selected-bom.json").write_text(json.dumps(bom()))
        for failed_script in ("validate-release.sh", "repackage-helm.sh", "smoke-public-artifacts.sh"):
            with self.subTest(failed_script=failed_script):
                result = self.bash(f'''
dnf() {{ :; }}
yq() {{ :; }}
preflight() {{ :; }}
get_secret() {{ echo fixture; }}
python3() {{ :; }}
bash() {{
  echo "Script: $1"
  [[ $1 != */{failed_script} ]] || return 23
}}
source "{SCRIPTS}/run-promotion.sh"
''', expected=23)
                for publisher in ("promote-images.sh", "preflight-release.sh", "publish-helm.sh", "publish-olm.sh"):
                    self.assertNotIn(publisher, result.stdout)
                self.assertNotIn("promotion-receipt", result.stdout)


    def test_promotion_names_failed_stage_and_stops(self):
        (self.workspace / "selected-bom.json").write_text(json.dumps(bom()))
        result = self.bash(f'''
dnf() {{ :; }}
yq() {{ :; }}
preflight() {{ :; }}
get_secret() {{ echo secret-must-not-appear; }}
python3() {{ :; }}
bash() {{
  echo "Script: $1"
  [[ $1 != */publish-helm.sh ]] || return 23
}}
source "{SCRIPTS}/run-promotion.sh"
''', expected=23)
        self.assertIn("PASSED [candidate-and-e2e]", result.stdout)
        self.assertIn("PASSED [versioned-images]", result.stdout)
        self.assertIn("FAILED [publish-helm]", result.stderr)
        self.assertIn("exit code 23", result.stderr)
        self.assertNotIn("publish-olm.sh", result.stdout)
        self.assertNotIn("secret-must-not-appear", result.stdout + result.stderr)
        self.assertLess(result.stdout.index("PASSED [public-artifact-smoke]"),
                        result.stdout.index("CHECK [redhat-images]"))


    def test_publishers_use_plain_github_token_and_nonsecret_commit_identity(self):
        for name in ("run-promotion.sh", "publish-helm.sh", "publish-olm.sh"):
            script = (SCRIPTS / name).read_text()
            with self.subTest(script=name):
                self.assertIn("GH_TOKEN=$(get_secret github-token)", script)
                self.assertNotIn("github-instana-agent-build", script)
                self.assertNotIn(".token'", script)
        helm = (SCRIPTS / "publish-helm.sh").read_text()
        self.assertIn('config user.email "instanacd@instana.com"', helm)
        self.assertIn('config user.name "Instana CD"', helm)


    def test_redhat_registry_secret_used_for_copy_and_preflight_login(self):
        for name in ("promote-images.sh", "preflight-release.sh"):
            script = (SCRIPTS / name).read_text()
            with self.subTest(script=name):
                self.assertIn("get_secret redhat-registry", script)
                self.assertNotIn("quay-redhat-isv-push-credentials", script)
                self.assertIn(".username", script)
                self.assertIn(".password", script)
        preflight = (SCRIPTS / "preflight-release.sh").read_text()
        self.assertIn(".token | strings | select(length > 0)", preflight)
        self.assertNotIn("get_secret redhat-pyxis-api-token", preflight)
        self.assertIn("--certification-component-id=", preflight)
        self.assertNotIn("--certification-project-id", preflight)


    def test_preflight_installer_and_promotion_invocation(self):
        installer = (SCRIPTS / "installPreflight.sh").read_text()
        self.assertIn("# renovate: datasource=github-releases depName=redhat-openshift-ecosystem/openshift-preflight", installer)
        self.assertIn('PREFLIGHT_VERSION="1.23.0"', installer)

        renovate = json.loads((SCRIPTS.parents[1] / "renovate.json").read_text())
        matching_managers = [
            m for m in renovate.get("customManagers", [])
            if any("installPreflight" in pattern for pattern in m.get("managerFilePatterns", []))
        ]
        self.assertTrue(matching_managers)
        import re
        py_regex = matching_managers[0]["matchStrings"][0].replace("(?<", "(?P<")
        match = re.search(py_regex, installer)
        self.assertIsNotNone(match)
        self.assertEqual(match.group("datasource"), "github-releases")
        self.assertEqual(match.group("depName"), "redhat-openshift-ecosystem/openshift-preflight")
        self.assertEqual(match.group("currentValue"), "1.23.0")

        result = self.bash(f'''
curl() {{
  echo "curl called with: $@"
  local prev=""
  for arg in "$@"; do
    if [[ "$prev" == "-o" ]]; then
      touch "$arg"
      chmod +x "$arg"
    fi
    prev="$arg"
  done
}}
INSTALL_DIR="{self.workspace}/bin" source "{SCRIPTS}/installPreflight.sh" amd64 linux
''')
        self.assertIn("Installing Red Hat OpenShift Preflight 1.23.0 (linux-amd64)", result.stdout)
        self.assertIn("preflight-linux-amd64", result.stdout)
        self.assertTrue((self.workspace / "bin" / "preflight").exists())

        promotion = (SCRIPTS / "run-promotion.sh").read_text()
        self.assertIn('bash "${SCRIPT_DIR}/installPreflight.sh"', promotion)


    def test_image_copy_retains_digest_and_rejects_conflict(self):
        code = (SCRIPTS / "promote-images.sh").read_text().split("copy_version() {", 1)[1].split('case "${PROMOTION_PHASE', 1)[0]
        for remote, rc in (("sha256:expected", 0), ("sha256:conflict", 1)):
            self.bash(f'''
DIGEST=sha256:expected
copy_version() {{{code}
skopeo() {{
  case "$1" in
    list-tags) echo '{{"Tags":["2.2.24"]}}' ;;
    inspect) echo {remote} ;;
    *) echo 'Unexpected copy of existing image' >&2; exit 99 ;;
  esac
}}
copy_version icr.io/instana/operator:2.2.24 fixture
''', expected=rc)

    def test_image_copy_moves_conflicting_tag_only_when_overwrite_allowed(self):
        code = (SCRIPTS / "promote-images.sh").read_text().split("copy_version() {", 1)[1].split('case "${PROMOTION_PHASE', 1)[0]
        self.bash(f'''
DIGEST=sha256:expected SRC=src ICR_KEY=fixture
copy_version() {{{code}
copied=false
skopeo() {{
  case "$1" in
    list-tags) echo '{{"Tags":["2.2.24"]}}' ;;
    inspect) [[ $copied == true ]] && echo sha256:expected || echo sha256:old ;;
    copy) copied=true ;;
  esac
}}
copy_version quay.io/example/repo:2.2.24 fixture true
[[ $copied == true ]]
''')




    def test_release_icr_reuses_dev_api_key(self):
        script = (SCRIPTS / "promote-images.sh").read_text()
        self.assertNotIn("icr-rel-api-key", script)
        phase = script.split("  versioned)\n", 1)[1].split("    ;;", 1)[0]
        self.bash(f'''
VERSION=2.2.24 ICR_KEY=fixture
get_secret() {{ echo 'get_secret must not be called' >&2; exit 98; }}
copy_version() {{
  [[ $2 == iamapikey:fixture ]] || exit 99
}}
{phase}
''')


    def test_olm_bundle_pins_operator_digest_and_images_txt_is_written(self):
        script = (SCRIPTS / "repackage-helm.sh").read_text()
        segment = "sed -i" + script.split("\nsed -i", 1)[1].split(
            'set_env repackaged-images-txt "${IMAGES_TXT}"', 1)[0]
        dev_ref = "icr.io/instana-agent-dev/instana-agent-operator:2.2.24-cand"
        digest = "sha256:" + "c" * 64
        self.bash(f'''
set_env() {{ :; }}
zip() {{ cp -r . "$WORKSPACE/zipped"; }}
PUBLIC_REPO=icr.io/instana/instana-agent-operator
PUBLIC_REF="$PUBLIC_REPO:2.2.24"
OPERATOR_MANIFEST_DIGEST={digest}
DEV_REF={dev_ref}
OPERATOR_OUT_DIR="$WORKSPACE/out"
OPERATOR_YAML="$OPERATOR_OUT_DIR/instana-agent-operator.yaml"
OLM_UNPACK_DIR="$WORKSPACE/unpack"
OLM_ZIP="$WORKSPACE/olm.zip"
STAGED_OLM="$WORKSPACE/staged.zip"
mkdir -p "$OPERATOR_OUT_DIR" "$OLM_UNPACK_DIR"
echo "image: $DEV_REF" > "$OPERATOR_YAML"
echo "containerImage: $DEV_REF" > "$OLM_UNPACK_DIR/csv.yaml"
{segment}
''')
        self.assertEqual((self.workspace / "out/instana-agent-operator.yaml").read_text(),
                         "image: icr.io/instana/instana-agent-operator:2.2.24\n")
        self.assertEqual((self.workspace / "zipped/csv.yaml").read_text(),
                         f"containerImage: icr.io/instana/instana-agent-operator@{digest}\n")
        self.assertEqual((self.workspace / "out/images.txt").read_text(),
                         "icr.io/instana/instana-agent-operator:2.2.24\nicr.io/instana/instana-agent-operator:latest\n")
        self.assertIn('repackaged-images-txt', script)

    def test_release_uploads_images_txt(self):
        publish = (SCRIPTS / "publish-helm.sh").read_text()
        self.assertIn('"${OLM_ZIP}" "${OPERATOR_YAML}" "${IMAGES_TXT}"', publish)
        self.assertIn("PUBLIC_IMAGES_TXT", (SCRIPTS / "run-promotion.sh").read_text())

    def test_public_csv_must_pin_operator_image_by_digest(self):
        import yaml
        spec = importlib.util.spec_from_file_location("validate_public", SCRIPTS / "validate-public-artifacts.py")
        validate_public = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(validate_public)
        validate = validate_public.validate

        repo, version, digest = "icr.io/instana/instana-agent-operator", "2.2.24", "sha256:" + "c" * 64
        for ref, ok in ((f"{repo}@{digest}", True), (f"{repo}:{version}", False)):
            with self.subTest(ref=ref), tempfile.TemporaryDirectory() as tmp:
                out = Path(tmp)
                deployment = {"kind": "Deployment", "metadata": {
                    "name": "instana-agent-controller-manager",
                    "labels": {"app.kubernetes.io/operator-version": version}},
                    "spec": {"template": {"spec": {"containers": [{"image": f"{repo}:{version}"}]}}}}
                for name in ("rendered.yaml", "fallback.yaml", "manifest.yaml"):
                    (out / name).write_text(yaml.safe_dump(deployment))
                (out / "instana-agent/crds").mkdir(parents=True)
                (out / "instana-agent/Chart.yaml").write_text(
                    yaml.safe_dump({"version": version, "appVersion": version}))
                for crd in ("agents.instana.io", "agentsremote.instana.io"):
                    (out / f"instana-agent/crds/{crd}.yaml").write_text(
                        yaml.safe_dump({"metadata": {"name": crd}}))
                (out / "olm/manifests").mkdir(parents=True)
                (out / "olm/manifests/a.clusterserviceversion.yaml").write_text(yaml.safe_dump({
                    "metadata": {"annotations": {"containerImage": ref}},
                    "spec": {"version": version, "replaces": "instana-agent-operator.v2.2.23",
                             "relatedImages": [{"name": "manager", "image": ref}],
                             "install": {"spec": {"deployments": [
                                 {"spec": {"template": {"spec": {"containers": [{"image": ref}]}}}}]}}}}))
                if ok:
                    validate(version, out / "manifest.yaml", out, "2.2.23", digest)
                else:
                    with self.assertRaisesRegex(ValueError, "pinned by digest"):
                        validate(version, out / "manifest.yaml", out, "2.2.23", digest)

    def test_latest_guard_compares_version_tags_not_image_label(self):
        script = (SCRIPTS / "promote-images.sh").read_text()
        self.assertNotIn(".Labels.version", script)
        phase = script.split("  latest)\n", 1)[1].split("    ;;", 1)[0]
        for tags, rc in (('["latest", "2.2.23", "2.2.24", "f7222277fa0d"]', 0),
                         ('["2.2.23", "v2.2.25"]', 1),
                         ('["2.3.0"]', 1)):
            with self.subTest(tags=tags):
                result = self.bash(f'''
export RELEASE_SCRIPTS="{SCRIPTS}"
VERSION=2.2.24 ICR_KEY=fixture SRC=src
skopeo() {{
  case "$1" in
    list-tags) echo '{{"Tags": {tags}}}' ;;
    copy) echo "COPIED" ;;
    *) exit 99 ;;
  esac
}}
{phase}
''', expected=rc)
                self.assertEqual("COPIED" in result.stdout, rc == 0)


class ArchiveTest(unittest.TestCase):
    def test_marketplace_transform_preserves_catalog_contract(self):
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp) / "bundle.zip"
            with zipfile.ZipFile(archive, "w") as source:
                source.writestr("manifests/instana-agent-operator.clusterserviceversion.yaml",
                                "metadata:\n  annotations: {}\nspec:\n  version: 2.2.24\n")
                source.writestr("metadata/annotations.yaml", "annotations: {}\n")
            files = bundle_files(archive, VERSION, "instana-agent-operator-rhmp")
            csv = next(value for name, value in files.items() if name.endswith(".clusterserviceversion.yaml"))
            self.assertIn("marketplace.openshift.io/remote-workflow", csv)
            self.assertTrue(all("/instana-agent-operator-rhmp/2.2.24/" in name for name in files))



if __name__ == "__main__":
    unittest.main()
