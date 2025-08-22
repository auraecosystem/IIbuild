use anyhow::Result;
use parser::ProjectJson;
use std::io::Write as _;
use testcase::TestCase;

#[test]
fn caches_correctly() -> Result<()> {
    let tc = TestCase::new()?;
    let content = ProjectJson::create(&tc.out_dir())?;
    let build_gn = tc.source_dir().join("BUILD.gn");
    let before = std::fs::read_to_string(&build_gn)?;
    let after = before.replace("hello", "goodbye");
    let mtime = std::fs::metadata(&build_gn)?.modified()?;

    std::fs::write(&build_gn, after)?;
    let content2 = ProjectJson::create(&tc.out_dir())?;
    assert_ne!(content, content2, "Content should not be cached");

    // Override the mtime to fake it having not changed.
    let mut f = std::fs::File::create(&build_gn)?;
    f.write_all(before.as_bytes())?;
    f.set_modified(mtime)?;

    std::fs::write(&build_gn, before)?;

    let content3 = ProjectJson::create(&tc.out_dir())?;
    assert_eq!(content, content3, "Content should be cached");
    Ok(())
}
