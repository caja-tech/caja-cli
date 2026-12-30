#!/usr/bin/env node

const os = require('os');
const path = require('path');
const { spawn } = require('child_process');

const platform = os.platform();
const arch = os.arch();

// Determine the package name for the current platform and architecture
const packageName = `@caja/cli-${platform}-${arch}`;

let binPath;
try {
  // Use require.resolve to find the path to the optional dependency package
  const packagePath = require.resolve(`${packageName}/package.json`);
  const packageDir = path.dirname(packagePath);
  
  // The binary name is 'caja' (or 'caja.exe' on Windows)
  const binName = platform === 'win32' ? 'caja.exe' : 'caja';
  binPath = path.join(packageDir, 'bin', binName);
} catch (error) {
  console.error(`Error: Unsupported platform or architecture: ${platform}-${arch}`);
  console.error(`The package ${packageName} could not be found.`);
  console.error('Make sure you have installed the correct optional dependencies.');
  process.exit(1);
}

// Spawn the binary, passing all arguments from the original command line. It
// decides what a signal does, so that a server can finish its requests: this
// process only ends after it. Ctrl+C reaches both from the terminal.
const child = spawn(binPath, process.argv.slice(2), { stdio: 'inherit' });
process.on('SIGINT', () => {});
process.on('SIGTERM', () => child.kill('SIGTERM'));

child.on('error', (error) => {
  console.error(`Failed to execute binary: ${error.message}`);
  process.exit(1);
});
child.on('exit', (status, signal) => {
  // What a shell reports for a program that a signal ended.
  process.exit(signal ? 128 + os.constants.signals[signal] : status);
});
