#!/bin/bash

# Simple single test runner
# Usage: CLI=path/to/klein ./runner.sh <testcase> <backend>
# Example: CLI=output/klein ./runner.sh fibonacci_test openai

set -e  # Exit on any error

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
NC='\033[0m' # No Color

# Load environment variables from .env if present (project root)
if [ -f ".env" ]; then
    # Export variables defined in .env to child processes
    set -a
    # shellcheck disable=SC1091
    . ./.env
    set +a
fi

# Check if CLI is set
if [ -z "$CLI" ]; then
    echo "Error: CLI environment variable is not set"
    echo "Usage: CLI=path/to/klein ./testsuite/runner.sh <testcase> <backend>"
    echo "Example: CLI=output/klein ./testsuite/runner.sh fibonacci gemini"
    exit 1
fi

# Check if the binary exists
if [ ! -x "$CLI" ]; then
    echo "Error: CLI binary '$CLI' does not exist or is not executable"
    exit 1
fi

# Get script directory
script_dir="$(cd "$(dirname "$0")" && pwd)"

# Parse arguments
if [ $# -eq 0 ]; then
    echo -e "${BLUE}🧪 Available Test Cases:${NC}"
    find "${script_dir}/testcases" -maxdepth 1 -type d -name "*" | grep -v "/testcases$" | sort | while read testcase_dir; do
        testcase_name=$(basename "$testcase_dir")
        echo "  • $testcase_name"
    done
    echo ""
    echo -e "${BLUE}🔧 Available Backends:${NC}"
    find "${script_dir}/backends" -maxdepth 1 -name "*.toml" | sort | while read backend_file; do
        backend_name=$(basename "$backend_file" .toml)
        echo "  • $backend_name"
    done
    echo ""
    echo "Usage: CLI=path/to/klein ./runner.sh <testcase> <backend>"
    echo "   or: CLI=path/to/klein ./runner.sh <testcase>  # runs with openai"
    exit 0
fi

testcase_name="$1"
backend_name="${2:-openai}"  # Default to openai

# Validate testcase
testcase_dir="${script_dir}/testcases/${testcase_name}"
if [ ! -d "$testcase_dir" ]; then
    echo -e "${RED}Error: Testcase '$testcase_name' not found${NC}"
    echo "Available testcases:"
    find "${script_dir}/testcases" -maxdepth 1 -type d -name "*" | grep -v "/testcases$" | sort | while read dir; do
        echo "  • $(basename "$dir")"
    done
    exit 1
fi

# Validate backend
backend_file="${script_dir}/backends/${backend_name}.toml"
if [ ! -f "$backend_file" ]; then
    echo -e "${RED}Error: Backend '$backend_name' not found${NC}"
    echo "Available backends:"
    find "${script_dir}/backends" -maxdepth 1 -name "*.toml" | sort | while read file; do
        echo "  • $(basename "$file" .toml)"
    done
    exit 1
fi

# Check required test files
if [ ! -f "$testcase_dir/prompt.txt" ]; then
    echo -e "${RED}Error: $testcase_name/prompt.txt not found${NC}"
    exit 1
fi

if [ ! -f "$testcase_dir/check.sh" ] || [ ! -x "$testcase_dir/check.sh" ]; then
    echo -e "${RED}Error: $testcase_name/check.sh not found or not executable${NC}"
    exit 1
fi

echo -e "${BLUE}🧪 Running Single Test${NC}"
echo -e "${CYAN}Testcase: $testcase_name${NC}"
echo -e "${CYAN}Backend: $backend_name${NC}"
echo -e "${BLUE}Binary: $CLI${NC}"
echo ""

# Create temporary files  
output_file=$(mktemp)
error_file=$(mktemp)

# Create a temporary directory for the test to run in isolation
temp_test_dir=$(mktemp -d)
echo -e "${YELLOW}🗂️  Created temporary test directory: $temp_test_dir${NC}"

# Copy only the testcase's fixtures. The model works in this directory, so the
# harness files (prompt, grading script, config) must never appear in it: models
# do read them, and a multi-turn prompt.txt also gives away the later turns.
echo -e "${YELLOW}📋 Copying test fixtures to temporary directory...${NC}"
for entry in "$testcase_dir"/*; do
    case "$(basename "$entry")" in
        prompt.txt|check.sh|config.json|run.sh) ;;
        *) cp -r "$entry" "$temp_test_dir/" ;;
    esac
done

# Use the temporary directory as the working directory (complete isolation)
test_work_dir="$temp_test_dir"
echo "Test working directory: $test_work_dir"

# Note: No need for git clean since we're in a fresh temp directory

# Harness files are used from the testcase directory, not copied
prompt_file="$testcase_dir/prompt.txt"
run_script="$testcase_dir/run.sh"

# Read per-testcase config.json for extra CLI flags (role, allowed_tools)
extra_flags=""
testcase_config="$testcase_dir/config.json"
if [ -f "$testcase_config" ]; then
    # "skill" was this key's name until klein's --skill flag became --role
    if python3 -c "import json,sys; sys.exit('skill' not in json.load(open('$testcase_config')))" 2>/dev/null; then
        echo -e "${RED}Error: $testcase_name/config.json uses the removed \"skill\" key; use \"role\"${NC}"
        exit 1
    fi
    # Read role override
    tc_role=$(python3 -c "import json,sys; d=json.load(open('$testcase_config')); print(d.get('role',''))" 2>/dev/null || true)
    if [ -n "$tc_role" ]; then
        extra_flags="$extra_flags --role $tc_role"
    fi
    # Read allowed_tools override (array → comma-separated)
    tc_tools=$(python3 -c "import json,sys; d=json.load(open('$testcase_config')); t=d.get('allowed_tools',[]); print(','.join(t)) if t else print('')" 2>/dev/null || true)
    if [ -n "$tc_tools" ]; then
        extra_flags="$extra_flags --allowed-tools $tc_tools"
    fi
    if [ -n "$extra_flags" ]; then
        echo -e "${YELLOW}📝 Testcase config: $extra_flags${NC}"
    fi
fi

# Check if custom run.sh exists and use it, otherwise use default command
if [ -f "$run_script" ] && [ -x "$run_script" ]; then
    echo -e "${CYAN}Running: $run_script $CLI $test_work_dir $backend_file $prompt_file${NC}"
    if "$run_script" "$CLI" "$test_work_dir" "$backend_file" "$prompt_file" > "$output_file" 2> "$error_file"; then
        exit_code=0
    else
        exit_code=$?
    fi
else
    echo -e "${CYAN}Running: $CLI --workdir $test_work_dir --settings $backend_file $extra_flags -f $prompt_file${NC}"
    if "$CLI" --workdir "$test_work_dir" --settings "$backend_file" $extra_flags -f "$prompt_file" > "$output_file" 2> "$error_file"; then
        exit_code=0
    else
        exit_code=$?
    fi
fi

echo ""
echo -e "${BLUE}📋 Test Output:${NC}"
echo "----------------------------------------"
cat "$output_file"
echo "----------------------------------------"

if [ $exit_code -eq 0 ]; then
    # klein has exited, so the helper that check scripts call as
    # ./extract_response.sh can go into the working directory now
    cp "$script_dir/extract_response.sh" "$test_work_dir/"
    chmod +x "$test_work_dir/extract_response.sh"

    # Run the check script with the test working directory as its cwd
    echo -e "${YELLOW}🔍 Running validation check in: $test_work_dir${NC}"
    
    if (cd "$test_work_dir" && TESTSUITE_DIR="$script_dir" "$testcase_dir/check.sh" "$output_file" "$error_file"); then
        echo ""
        echo -e "${GREEN}✅ PASS: $testcase_name × $backend_name${NC}"
        # Clean up temporary directory and files
        echo -e "${YELLOW}🧹 Cleaning up temporary directory: $temp_test_dir${NC}"
        rm -rf "$temp_test_dir"
        rm -f "$output_file" "$error_file"
        exit 0
    else
        echo ""
        echo -e "${RED}❌ FAIL: $testcase_name × $backend_name (check script failed)${NC}"
        echo -e "${YELLOW}Error output:${NC}"
        cat "$error_file"
        echo -e "${YELLOW}Test directory contents:${NC}"
        ls -la "$test_work_dir"
        echo -e "${YELLOW}💾 Temporary directory preserved for debugging: $temp_test_dir${NC}"
        echo -e "${YELLOW}    (Will be cleaned up automatically on next test run)${NC}"
        # Clean up temporary files but preserve temp directory for debugging
        rm -f "$output_file" "$error_file"
        exit 1
    fi
else
    echo -e "${RED}❌ FAIL: $testcase_name × $backend_name (klein execution failed, exit code: $exit_code)${NC}"
    echo -e "${YELLOW}Error output:${NC}"
    cat "$error_file"
    echo -e "${YELLOW}💾 Temporary directory preserved for debugging: $temp_test_dir${NC}"
    echo -e "${YELLOW}    (Will be cleaned up automatically on next test run)${NC}"
    # Clean up temporary files but preserve temp directory for debugging
    rm -f "$output_file" "$error_file"
    exit 1
fi
