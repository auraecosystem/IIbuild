use anyhow::Result;
use rayon::iter::IntoParallelRefIterator as _;
use rayon::iter::ParallelIterator as _;
use serde::{Deserialize, Deserializer};
use std::collections::HashMap;
use std::path::Path;
use std::path::PathBuf;
use tracing::debug;
use tracing::info;
use tracing::instrument;
use tracing::warn;

#[derive(Debug, Eq, Hash, PartialEq, Ord, PartialOrd)]
struct GnPath(PathBuf);

impl<'de> Deserialize<'de> for GnPath {
    fn deserialize<D>(deserializer: D) -> Result<GnPath, D::Error>
    where
        D: Deserializer<'de>,
    {
        let path = String::deserialize(deserializer)?;
        if !path.starts_with("//") {
            return Err(serde::de::Error::custom("Path must start with '//'"));
        }
        Ok(GnPath(PathBuf::from(&path.as_str()[2..])))
    }
}

#[derive(Debug, Eq, Hash, PartialEq, Ord, PartialOrd)]
struct Label {
    pub package: PathBuf,
    pub name: String,
}

impl<'de> Deserialize<'de> for Label {
    fn deserialize<D>(deserializer: D) -> Result<Label, D::Error>
    where
        D: Deserializer<'de>,
    {
        let path = String::deserialize(deserializer)?;
        if !path.starts_with("//") {
            Err(serde::de::Error::custom("Label must start with '//'"))
        } else if let Some((package, name)) = path[2..].split_once(':') {
            Ok(Label {
                package: PathBuf::from(package),
                name: name.to_string(),
            })
        } else {
            Err(serde::de::Error::custom("Label must contain ':'"))
        }
    }
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
struct BuildSettings {
    build_dir: PathBuf,
    default_toolchain: Label,
    gen_input_files: Vec<GnPath>,
    root_path: PathBuf,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(untagged)]
enum PublicAttr {
    String { public: String },
    Vec { public: Vec<GnPath> },
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
struct Target {
    sources: Option<Vec<GnPath>>,
    #[serde(flatten)]
    public: PublicAttr,
    #[serde(rename = "type")]
    kind: String,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
pub struct ProjectJson {
    build_settings: BuildSettings,
    targets: HashMap<Label, Target>,
}

#[instrument]
fn regenerate_json(out_dir: &Path) -> Result<()> {
    let mut cmd = std::process::Command::new("gn");
    cmd.args(["gen", "--ide=json", "."]).current_dir(out_dir);
    info!("Running {:?}", cmd);
    cmd.status()?;
    Ok(())
}

#[instrument]
fn read_file(path: &Path) -> std::io::Result<Vec<u8>> {
    debug!("Reading file: {:?}", path);
    std::fs::read(path)
}

#[instrument(skip_all)]
fn parse_project_json(content: &[u8]) -> Result<ProjectJson> {
    debug!("Parsing project.json");
    Ok(serde_json::from_slice(content)?)
}

#[instrument(skip(project))]
fn up_to_date(source: &Path, project: &ProjectJson) -> Result<bool> {
    let json_mtime = std::fs::metadata(source)?.modified()?;
    Ok(project.build_settings.gen_input_files.par_iter().all(|path| {
        let full_path = project.build_settings.root_path.join(&path.0);
        match full_path.metadata() {
            Ok(metadata) => metadata.modified().map(|mtime| mtime < json_mtime).unwrap_or(false),
            Err(e) => {
                if e.kind() != std::io::ErrorKind::NotFound {
                    warn!("Error while attempting to get metadata on {full_path:?}, assuming it's changed");
                }
                false
            }
        }
    }))
}

impl ProjectJson {
    pub fn create(out_dir: &Path) -> Result<Self> {
        let project_path = out_dir.join("project.json");
        // For some reason, opening the file then doing serde_json::from_reader
        // is *horrifically* slow - 3 seconds for a 1MB file.
        let content = match read_file(&project_path) {
            Ok(content) => content,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                info!("project.json not found, generating it");
                regenerate_json(out_dir)?;
                // Return early because we know we're up to date.
                return parse_project_json(&read_file(&project_path)?);
            }
            Err(e) => return Err(e.into()),
        };
        let project = parse_project_json(&content)?;

        if !up_to_date(&project_path, &project)? {
            info!(
                "Some input files have changed since the last generation, regenerating GN output"
            );
            regenerate_json(out_dir)?;
            parse_project_json(&read_file(&project_path)?)
        } else {
            Ok(project)
        }
    }
}
