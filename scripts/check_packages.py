"""Check a complete CPA release directory before publishing it."""
import hashlib
from pathlib import Path
import subprocess
import sys
import tempfile
import zipfile


def check_packages(directory: Path, version: str) -> None:
    platforms = {
        "darwin_amd64": "dylib",
        "darwin_arm64": "dylib",
        "linux_amd64": "so",
        "linux_arm64": "so",
        "windows_amd64": "dll",
        "windows_arm64": "dll",
    }
    expected = {f"cpa-minimax-oauth_{version}_{key}.zip" for key in platforms}
    actual = {path.name for path in directory.glob("*.zip")}
    if actual != expected:
        raise ValueError(f"Missing or unexpected packages: {sorted(expected ^ actual)}")

    checksums = []
    with tempfile.TemporaryDirectory() as tmp:
        for target, extension in platforms.items():
            package = directory / f"cpa-minimax-oauth_{version}_{target}.zip"
            library = f"cpa-minimax-oauth.{extension}"
            with zipfile.ZipFile(package) as archive:
                if sorted(archive.namelist()) != ["LICENSE", library]:
                    raise ValueError(f"{package}: expected {library} and LICENSE")
                if archive.read("LICENSE") != (Path(__file__).resolve().parents[1] / "LICENSE").read_bytes():
                    raise ValueError(f"{package}: LICENSE differs from the repository")
                binary = archive.extract(library, tmp)
            # Read the Go build metadata without running a foreign binary.
            metadata = subprocess.check_output(["go", "version", "-m", binary], text=True)
            os_name, arch = target.split("_")
            for field in ("-buildmode=c-shared", f"GOOS={os_name}", f"GOARCH={arch}"):
                if field not in metadata.split():
                    raise ValueError(f"{package}: missing {field}")
            digest = hashlib.sha256(package.read_bytes()).hexdigest()
            checksums.append(f"{digest}  {package.name}\n")
    (directory / "checksums.txt").write_text("".join(checksums), encoding="utf-8")


if __name__ == "__main__":
    check_packages(Path(sys.argv[1]), sys.argv[2])
