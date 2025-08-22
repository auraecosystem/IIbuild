use clap::Parser;
use std::path::PathBuf;

use parser::ProjectJson;

#[derive(Parser)]
#[command(version, about, long_about = None)]
struct Args {
    #[arg(short = 'C')]
    out_dir: PathBuf,

    #[arg(long, default_value = "info")]
    log_level: tracing::Level,
}

fn main() -> anyhow::Result<()> {
    let args = Args::parse();

    let (non_blocking, _guard) = tracing_appender::non_blocking(std::io::stdout());
    tracing_subscriber::fmt()
        .with_writer(non_blocking)
        .with_max_level(args.log_level)
        .init();

    // Load the build settings from a JSON file
    let _ = ProjectJson::create(&args.out_dir)?;

    Ok(())
}
