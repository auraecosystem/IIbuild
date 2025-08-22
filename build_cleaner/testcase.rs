use anyhow::bail;
use anyhow::Context as _;
use anyhow::Result;
use runfiles::rlocation;
use runfiles::Runfiles;
use std::path::Path;
use std::path::PathBuf;
use tempdir::TempDir;
use tracing::info;

pub struct TestCase {
    td: TempDir,
}

fn copy_dir_recursive(src: &Path, dst: &Path) -> Result<()> {
    std::fs::create_dir_all(dst)?;
    for entry in std::fs::read_dir(src)? {
        let entry = entry?;
        let ty = entry.file_type()?;
        let dst = dst.join(entry.file_name());
        if ty.is_dir() {
            copy_dir_recursive(&entry.path(), &dst)?;
        } else {
            std::fs::copy(entry.path(), &dst)?;
        }
    }
    Ok(())
}

impl TestCase {
    pub fn new() -> Result<TestCase> {
        let (non_blocking, _guard) = tracing_appender::non_blocking(std::io::stdout());
        tracing_subscriber::fmt().with_writer(non_blocking).init();

        let r = Runfiles::create()?;

        let tc = TestCase {
            td: TempDir::new("build_cleaner")?,
        };
        // Manifest based runfiles don't allow you to look up directories, only files.
        let testdata = rlocation!(r, "chrome_build/build_cleaner/testdata/BUILD.gn")
            .context("Failed to find testdata")?;
        copy_dir_recursive(testdata.parent().unwrap(), tc.source_dir())?;

        std::fs::create_dir_all(tc.out_dir()).context("Failed to create out dir")?;
        std::fs::write(tc.out_dir().join("args.gn"), "")
            .context("Failed to create args.gn file")?;
        info!(
            "Generating initial GN output directory at {:?}",
            tc.out_dir()
        );
        let mut cmd = std::process::Command::new("gn");
        cmd.args(["gen", "."]).current_dir(tc.out_dir());
        info!("Running: {:?}", cmd);
        if !cmd
            .status()
            .context("Failed to collect exit status")?
            .success()
        {
            bail!("GN generation failed");
        }
        Ok(tc)
    }

    pub fn source_dir(&self) -> &Path {
        self.td.path()
    }

    pub fn out_dir(&self) -> PathBuf {
        self.source_dir().join("out/Default")
    }
}
