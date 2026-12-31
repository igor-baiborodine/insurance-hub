"""Disposable integration tests for Go dashboard validation targets."""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import sys
import time
from dataclasses import dataclass
from pathlib import Path

import pytest

from scripts.python.process_runner import CommandError, child_environment, run_command

pytestmark = pytest.mark.integration
TOOL_NAMES = (
    "buf",
    "protoc-gen-go",
    "protoc-gen-go-grpc",
    "protoc-gen-grpc-gateway",
    "protoc-gen-openapiv2",
    "golangci-lint",
    "govulncheck",
)
IGNORED_DIRECTORIES = {".git", ".tools", ".venv", "__pycache__", ".pytest_cache", ".ruff_cache"}
COVERAGE_OUTPUTS = frozenset(
    {"coverage.txt", "integration-coverage.txt", "elasticsearch-integration-coverage.txt"}
)
PROTO_SCHEMA = Path("api/dashboard/v1/dashboard_service.proto")
GENERATED_PACKAGE = Path("gen/dashboard/v1")


@dataclass(frozen=True)
class Tooling:
    make_arguments: tuple[str, ...]
    repository_root: Path
    temporary_root: Path
    base_fixture: Path
    deadline: float
    go: str
    uv: str


def _ignore(_: str, names: list[str]) -> set[str]:
    return {name for name in names if name in IGNORED_DIRECTORIES or name in COVERAGE_OUTPUTS}


def inventory(root: Path) -> dict[str, str]:
    result: dict[str, str] = {}
    for path in sorted(root.rglob("*")):
        relative = path.relative_to(root)
        if not path.is_file() or any(part in IGNORED_DIRECTORIES for part in relative.parts):
            continue
        result[relative.as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
    return result


@pytest.fixture(scope="module")
def tooling(tmp_path_factory: pytest.TempPathFactory) -> Tooling:
    module_root = Path(os.environ["MODULE_ROOT"]).resolve()
    repository_root = Path(os.environ["INSURANCE_HUB_ROOT"]).resolve()
    common_tooling = Path(os.environ["COMMON_GO_TOOLING_DIR"]).resolve()
    tools_bin = Path(os.environ["TOOLS_BIN"]).resolve()
    make_arguments = tuple(os.environ.get("MAKE_COMMAND", "make").split())
    assert make_arguments
    for tool in TOOL_NAMES:
        assert (tools_bin / tool).is_file(), f"missing pinned tool: {tools_bin / tool}"

    temporary_root = tmp_path_factory.mktemp("dashboard-service-tooling")
    base = temporary_root / "base"
    shutil.copytree(module_root, base, ignore=_ignore)
    shutil.copytree(common_tooling, base / ".common-go-tooling", ignore=_ignore)
    private_bin = base / ".tools" / "bin"
    private_bin.mkdir(parents=True)
    for tool in TOOL_NAMES:
        (private_bin / tool).symlink_to(tools_bin / tool)
    return Tooling(
        make_arguments,
        repository_root,
        temporary_root,
        base,
        time.monotonic() + 3_600,
        os.environ.get("GO", "go"),
        os.environ.get("UV", "uv"),
    )


def new_fixture(tooling: Tooling, name: str) -> Path:
    fixture = tooling.temporary_root / name / "services/dashboard-service"
    fixture.parent.mkdir(parents=True)
    shutil.copytree(tooling.base_fixture, fixture, symlinks=True)
    return fixture


def make_environment(tooling: Tooling) -> dict[str, str]:
    return child_environment(
        {
            "PYTHON": sys.executable,
            "COMMON_GO_TOOLING_PYTHON": sys.executable,
            "PYTHONDONTWRITEBYTECODE": "1",
        },
        preferred_executables=(tooling.go,),
    )


def run_target(
    tooling: Tooling,
    fixture: Path,
    name: str,
    target: str,
    *variables: str,
    expect_failure: str | None = None,
    allowed_mutations: frozenset[str] = frozenset(),
) -> None:
    before = inventory(fixture)
    log = tooling.temporary_root / "logs" / f"{name}.log"
    arguments = [
        *tooling.make_arguments,
        "--no-print-directory",
        "-C",
        str(fixture),
        target,
        *variables,
        f"GO={tooling.go}",
        f"UV={tooling.uv}",
        f"INSURANCE_HUB_ROOT={tooling.repository_root}",
        f"COMMON_GO_TOOLING_DIR={fixture / '.common-go-tooling'}",
    ]
    remaining = tooling.deadline - time.monotonic()
    if remaining <= 0:
        pytest.fail("test-tooling exceeded its 3600-second overall deadline")
    if expect_failure is None:
        try:
            run_command(
                arguments,
                cwd=fixture,
                env=make_environment(tooling),
                timeout_seconds=min(1_200, remaining),
                teardown_seconds=15,
                activity=f"test-tooling {name}",
                log_path=log,
            )
        except CommandError as error:
            pytest.fail(
                f"{name} could not establish a passing {target} baseline: {error}\n"
                f"{log.read_text(encoding='utf-8')}"
            )
    else:
        with pytest.raises(CommandError):
            run_command(
                arguments,
                cwd=fixture,
                env=make_environment(tooling),
                timeout_seconds=min(1_200, remaining),
                teardown_seconds=15,
                activity=f"test-tooling {name}",
                log_path=log,
            )
        assert expect_failure in log.read_text(encoding="utf-8")
    after = inventory(fixture)
    for path in allowed_mutations:
        before.pop(path, None)
        after.pop(path, None)
    assert before == after, f"{name} mutated its disposable checkout"


def mutate_fixture(fixture: Path, case: str) -> tuple[str, str, tuple[str, ...]]:
    if case == "dockerfile-config":
        path = fixture / "go-service-tooling.json"
        data = json.loads(path.read_text(encoding="utf-8"))
        data["dockerfile"]["instruction"] = "RUN controlled"  # type: ignore[index]
        path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
        return "dockerfile-generate", "unknown keys: instruction", ()
    if case == "format-new-file":
        (fixture / "tooling_format_defect.go").write_text(
            "package tooling\nfunc formatDefect( ){}\n", encoding="utf-8"
        )
        return (
            "format-check",
            "tooling_format_defect.go",
            ("FORMAT_FILES=tooling_format_defect.go",),
        )
    if case == "lint-only":
        path = fixture / "internal" / "config" / "tooling_lint_defect.go"
        path.write_text(
            'package config\n\nimport "os"\n\nfunc toolingLintDefect() { os.Chdir(".") }\n',
            encoding="utf-8",
        )
        return "lint", "errcheck", ()
    if case == "test":
        path = fixture / "internal" / "config" / "tooling_failure_test.go"
        path.write_text(
            'package config\n\nimport "testing"\n\n'
            'func TestToolingControlledFailure(t *testing.T) { t.Fatal("controlled test failure") }\n',
            encoding="utf-8",
        )
        return "test", ": test] Error", ()
    if case == "dependency":
        path = fixture / "go.mod"
        path.write_text(
            path.read_text(encoding="utf-8").replace(
                "google.golang.org/grpc v1.83.2", "google.golang.org/grpc v1.84.0"
            ),
            encoding="utf-8",
        )
        return "check-deps", "go.mod is not synchronized with update-deps", ()
    if case == "proto-format":
        path = fixture / PROTO_SCHEMA
        path.write_text(
            path.read_text(encoding="utf-8").replace("  rpc GetTotalSales", "rpc GetTotalSales"),
            encoding="utf-8",
        )
        return "format-proto-check", "rpc GetTotalSales", ()
    if case == "proto-lint":
        path = fixture / PROTO_SCHEMA
        path.write_text(
            path.read_text(encoding="utf-8").replace(
                "string sale_date_from = 2", "string BadName = 2", 1
            ),
            encoding="utf-8",
        )
        return "lint-proto", "should be lower_snake_case", ()
    if case == "proto-breaking":
        path = fixture / PROTO_SCHEMA
        content = path.read_text(encoding="utf-8")
        start = content.index("message SalesValue {")
        path.write_text(
            content[:start]
            + content[start:].replace("int64 policies_count = 1;", "int64 policies_count = 3;", 1),
            encoding="utf-8",
        )
        return "check-proto-breaking", 'Previously present field "1"', ()
    if case == "gateway-contract":
        path = fixture / "testdata" / "http-contract.json"
        path.write_text(
            path.read_text(encoding="utf-8").replace(
                '"path": "/dashboard/totalsales"', '"path": "/dashboard/changed"'
            ),
            encoding="utf-8",
        )
        return "check-gateway-contract", "Swagger paths differ from the contract", ()
    if case == "gateway-startup":
        path = fixture / "internal" / "service" / "service.go"
        path.write_text(
            path.read_text(encoding="utf-8").replace(
                "go func() { businessResult <- runtime.businessServer.Serve(runtime.businessListener) }()",
                "go func() { businessResult <- nil }()",
                1,
            ),
            encoding="utf-8",
        )
        return "test", ": test] Error", ("TEST_PACKAGES=./internal/service",)
    if case == "source-version":
        path = fixture / "internal" / "config" / "config.go"
        path.write_text(
            path.read_text(encoding="utf-8").replace("return !allZero", "return true", 1),
            encoding="utf-8",
        )
        return (
            "test",
            ": test] Error",
            ("TEST_PACKAGES=./internal/config",),
        )
    generated = fixture / GENERATED_PACKAGE
    if case == "generated-modified":
        path = generated / "dashboard_service.pb.go"
        path.write_text(
            path.read_text(encoding="utf-8") + "\n// controlled drift\n", encoding="utf-8"
        )
        return "check-proto-drift", "generated output differs from regeneration", ()
    if case == "generated-unexpected":
        (generated / "unexpected.txt").write_text(
            "controlled unexpected output\n", encoding="utf-8"
        )
        return "check-proto-drift", "unexpected output in generated tree", ()
    if case == "generated-missing":
        (generated / "dashboard_service_grpc.pb.go").unlink()
        return "check-proto-drift", "missing expected output", ()
    if case == "generated-gateway-modified":
        path = generated / "dashboard_service.pb.gw.go"
        path.write_text(
            path.read_text(encoding="utf-8") + "\n// controlled gateway drift\n",
            encoding="utf-8",
        )
        return "check-proto-drift", "generated output differs from regeneration", ()
    if case == "generated-gateway-missing":
        (generated / "dashboard_service.pb.gw.go").unlink()
        return "check-proto-drift", "missing expected output", ()
    if case == "generated-gateway-extra":
        (generated / "unexpected.pb.gw.go").write_text(
            "// Code generated by controlled tooling test. DO NOT EDIT.\n\npackage dashboardv1\n",
            encoding="utf-8",
        )
        return "check-proto-drift", "stale generated output is no longer declared", ()
    openapi = fixture / "gen/openapiv2/dashboard/v1"
    if case == "generated-openapi-modified":
        path = openapi / "dashboard_service.swagger.json"
        path.write_text(path.read_text(encoding="utf-8") + "\n", encoding="utf-8")
        return "check-proto-drift", "generated output differs from regeneration", ()
    if case == "generated-openapi-missing":
        (openapi / "dashboard_service.swagger.json").unlink()
        return "check-proto-drift", "missing expected output", ()
    if case == "generated-openapi-extra":
        (openapi / "unexpected.swagger.json").write_text("{}\n", encoding="utf-8")
        return "check-proto-drift", "unexpected output in generated tree", ()
    if case == "generated-stale":
        (generated / "removed_service.pb.go").write_text(
            "// Code generated by controlled tooling test. DO NOT EDIT.\n\npackage dashboardv1\n",
            encoding="utf-8",
        )
        return "check-proto-drift", "stale generated output is no longer declared", ()
    raise AssertionError(f"unknown controlled case: {case}")


def test_non_race_test_target_passes_without_mutation(tooling: Tooling) -> None:
    fixture = new_fixture(tooling, "test-baseline")
    run_target(tooling, fixture, "test-baseline", "test")


@pytest.mark.parametrize(
    "case",
    [
        "dockerfile-config",
        "format-new-file",
        "lint-only",
        "test",
        "dependency",
        "proto-format",
        "proto-lint",
        "proto-breaking",
        "gateway-contract",
        "gateway-startup",
        "source-version",
        "generated-modified",
        "generated-unexpected",
        "generated-missing",
        "generated-gateway-modified",
        "generated-gateway-missing",
        "generated-gateway-extra",
        "generated-openapi-modified",
        "generated-openapi-missing",
        "generated-openapi-extra",
        "generated-stale",
    ],
)
def test_controlled_defect_is_rejected_without_mutation(tooling: Tooling, case: str) -> None:
    # given
    fixture = new_fixture(tooling, case)
    target, diagnostic, variables = mutate_fixture(fixture, case)

    # when / then
    run_target(tooling, fixture, case, target, *variables, expect_failure=diagnostic)


def test_dashboard_pr_check_runs_required_coverage(tooling: Tooling) -> None:
    # given
    fixture = new_fixture(tooling, "dashboard-pr-check")

    # when
    run_target(
        tooling,
        fixture,
        "dashboard-pr-check",
        "check-go-pr",
        "FORMAT_SCOPE=all",
        allowed_mutations=COVERAGE_OUTPUTS,
    )

    # then
    log = (tooling.temporary_root / "logs" / "dashboard-pr-check.log").read_text(encoding="utf-8")
    assert '-coverprofile="coverage.txt"' in log
    assert '-coverprofile="integration-coverage.txt"' in log
    for output in COVERAGE_OUTPUTS:
        assert (fixture / output).stat().st_size > 0
