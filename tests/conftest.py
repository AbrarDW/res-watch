import sys
from pathlib import Path

import psutil
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))


@pytest.fixture(scope="session")
def python_exe():
    """The interpreter binary this test run is actually executing in.

    On Windows, a venv's ``Scripts\\python.exe`` (``sys.executable``) is only a launcher: it
    starts the base install's python.exe as a child process. Spawning test children through
    it would add an extra process per child and break every count of a process's children.
    Elsewhere this is the same file as ``sys.executable``. Use it only for stdlib-only
    snippets, because the base interpreter does not see the venv's packages.
    """
    return psutil.Process().exe()
