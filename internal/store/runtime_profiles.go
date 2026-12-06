package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrInvalidRuntimeProfile  = errors.New("runtime profile requires a name, valid runtime key, digest-pinned image, and launcher")
	ErrInactiveRuntimeProfile = errors.New("runtime profile is inactive")
)

type RuntimeProfileVersion struct {
	ID              uuid.UUID `json:"id"`
	ProfileID       uuid.UUID `json:"profile_id"`
	Version         int       `json:"version"`
	Runtime         string    `json:"runtime"`
	Image           string    `json:"image"`
	SourceFilename  string    `json:"source_filename"`
	Executable      string    `json:"executable"`
	Arguments       []string  `json:"arguments"`
	ContractVersion string    `json:"contract_version"`
	CreatedAt       time.Time `json:"created_at"`
}

type RuntimeProfile struct {
	ID             uuid.UUID               `json:"id"`
	Name           string                  `json:"name"`
	Active         bool                    `json:"active"`
	CurrentVersion RuntimeProfileVersion   `json:"current_version"`
	Versions       []RuntimeProfileVersion `json:"versions,omitempty"`
	CreatedAt      time.Time               `json:"created_at"`
	UpdatedAt      time.Time               `json:"updated_at"`
}

type RuntimeProfileInput struct {
	Name            string   `json:"name"`
	Runtime         string   `json:"runtime"`
	Image           string   `json:"image"`
	SourceFilename  string   `json:"source_filename"`
	Executable      string   `json:"executable"`
	Arguments       []string `json:"arguments"`
	ContractVersion string   `json:"contract_version"`
}

var runtimeKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
var runtimeFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var runtimeExecutablePattern = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$|^[A-Za-z0-9._-]+$`)

func DefaultRuntimeDefinition(runtime string) (string, string, []string, bool) {
	switch runtime {
	case "python":
		return "task.py", "python", []string{"-c", pythonTaskAdapter}, true
	case "node":
		return "task.js", "node", []string{"-e", nodeTaskAdapter}, true
	default:
		return "", "", nil, false
	}
}

func normalizeRuntimeProfileInput(input RuntimeProfileInput) (RuntimeProfileInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Runtime = strings.TrimSpace(input.Runtime)
	input.Image = strings.TrimSpace(input.Image)
	input.SourceFilename = strings.TrimSpace(input.SourceFilename)
	input.Executable = strings.TrimSpace(input.Executable)
	if input.ContractVersion == "" {
		input.ContractVersion = "intervalis-task-v1"
	}
	if len(input.Name) < 1 || len(input.Name) > 120 || !runtimeKeyPattern.MatchString(input.Runtime) || !digestPinnedProfileImage(input.Image) {
		return input, ErrInvalidRuntimeProfile
	}
	if input.SourceFilename == "" || input.Executable == "" {
		filename, executable, _, builtin := DefaultRuntimeDefinition(input.Runtime)
		if !builtin {
			return input, ErrInvalidRuntimeProfile
		}
		if input.SourceFilename == "" {
			input.SourceFilename = filename
		}
		if input.Executable == "" {
			input.Executable = executable
		}
	}
	if len(input.Arguments) == 0 {
		input.Arguments = []string{}
	}
	if !runtimeFilePattern.MatchString(input.SourceFilename) || strings.Contains(input.SourceFilename, "..") ||
		!runtimeExecutablePattern.MatchString(input.Executable) || input.ContractVersion != "intervalis-task-v1" || len(input.Arguments) > 32 {
		return input, ErrInvalidRuntimeProfile
	}
	total := 0
	for _, arg := range input.Arguments {
		if strings.ContainsRune(arg, 0) || len(arg) > 8192 {
			return input, ErrInvalidRuntimeProfile
		}
		total += len(arg)
	}
	encoded, err := json.Marshal(input.Arguments)
	if err != nil || total > 16384 || len(encoded) > 16384 {
		return input, ErrInvalidRuntimeProfile
	}
	return input, nil
}

func RuntimeCommand(runtime string, executable string, arguments []string) (string, []string, error) {
	if executable == "" || len(arguments) == 0 {
		_, defaultExecutable, defaultArguments, ok := DefaultRuntimeDefinition(runtime)
		if !ok {
			return "", nil, fmt.Errorf("runtime %q has no declarative launcher", runtime)
		}
		if executable == "" {
			executable = defaultExecutable
		}
		if len(arguments) == 0 {
			arguments = defaultArguments
		}
	}
	if !runtimeKeyPattern.MatchString(runtime) || !runtimeExecutablePattern.MatchString(executable) || strings.Contains(executable, "..") || len(arguments) > 32 {
		return "", nil, ErrInvalidRuntimeProfile
	}
	total := 0
	for _, argument := range arguments {
		if strings.ContainsRune(argument, 0) || len(argument) > 8192 {
			return "", nil, ErrInvalidRuntimeProfile
		}
		total += len(argument)
	}
	if total > 16384 {
		return "", nil, ErrInvalidRuntimeProfile
	}
	return executable, arguments, nil
}

const pythonTaskAdapter = `import base64,json,os,subprocess,sys
e=json.load(sys.stdin.buffer)
with open(os.environ['INTERVALIS_INPUT_FILE'],'wb') as f: f.write(json.dumps(e['input'],separators=(',',':')).encode())
sf=os.open(os.environ['INTERVALIS_SECRETS_FILE'],os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
with os.fdopen(sf,'wb') as f: f.write(json.dumps(e.get('secrets',{}),separators=(',',':')).encode())
os.makedirs(os.environ['INTERVALIS_ARTIFACT_DIR'],mode=0o700,exist_ok=True)
s='/tmp/'+os.environ['INTERVALIS_SOURCE_FILENAME']
with open(s,'wb') as f: f.write(e['source'].encode())
p=subprocess.Popen([sys.executable,s],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
limit=max(0,int(os.environ.get('INTERVALIS_TASK_LOG_LIMIT','65536'))); used=0; truncated=False
while True:
 b=p.stdout.read(8192)
 if not b: break
 n=min(len(b),max(0,limit-used))
 if n: sys.stdout.buffer.write(b[:n]); used+=n
 if n<len(b): truncated=True
if truncated: sys.stdout.write('\n[output truncated]')
o=b'{}'
try:
 with open(os.environ['INTERVALIS_OUTPUT_FILE'],'rb') as f: o=f.read(65537)
except FileNotFoundError: pass
if len(o)>65536: o=b''
sys.stdout.write('\n__INTERVALIS_OUTPUT_V1__'+base64.b64encode(o).decode()+'\n')
sys.exit(p.wait())`

const nodeTaskAdapter = `const fs=require('fs'),cp=require('child_process');let b='';process.stdin.setEncoding('utf8');process.stdin.on('data',x=>{b+=x});process.stdin.on('end',()=>{const e=JSON.parse(b);fs.writeFileSync(process.env.INTERVALIS_INPUT_FILE,JSON.stringify(e.input));fs.writeFileSync(process.env.INTERVALIS_SECRETS_FILE,JSON.stringify(e.secrets||{}),{mode:0o600});fs.mkdirSync(process.env.INTERVALIS_ARTIFACT_DIR,{recursive:true,mode:0o700});const s='/tmp/'+process.env.INTERVALIS_SOURCE_FILENAME;fs.writeFileSync(s,e.source);const p=cp.spawn(process.execPath,[s],{stdio:['ignore','pipe','pipe']});let used=0,limit=Math.max(0,Number(process.env.INTERVALIS_TASK_LOG_LIMIT)||65536),truncated=false;const log=x=>{const room=Math.max(0,limit-used),y=x.subarray(0,room);if(y.length){process.stdout.write(y);used+=y.length}if(y.length<x.length)truncated=true};p.stdout.on('data',log);p.stderr.on('data',log);p.on('error',()=>{process.exitCode=127});p.on('close',code=>{if(truncated)process.stdout.write('\n[output truncated]');let o=Buffer.from('{}');try{o=fs.readFileSync(process.env.INTERVALIS_OUTPUT_FILE);if(o.length>65536)o=Buffer.alloc(0)}catch{}process.stdout.write('\n__INTERVALIS_OUTPUT_V1__'+o.toString('base64')+'\n');process.exitCode=code||0})})`

func (s *Store) ListRuntimeProfiles(ctx context.Context, includeInactive bool) ([]RuntimeProfile, error) {
	query := `SELECT p.id,p.name,p.active,p.created_at,p.updated_at,v.id,v.profile_id,v.version,v.runtime,v.image,v.source_filename,v.executable,v.arguments,v.contract_version,v.created_at
		FROM runtime_profiles p JOIN runtime_profile_versions v ON v.profile_id=p.id AND v.id=p.current_version_id`
	args := []any{}
	if !includeInactive {
		query += ` WHERE p.active`
	}
	query += ` ORDER BY lower(p.name),p.id`
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RuntimeProfile, 0)
	for rows.Next() {
		var p RuntimeProfile
		if err := rows.Scan(&p.ID, &p.Name, &p.Active, &p.CreatedAt, &p.UpdatedAt, &p.CurrentVersion.ID, &p.CurrentVersion.ProfileID, &p.CurrentVersion.Version, &p.CurrentVersion.Runtime, &p.CurrentVersion.Image, &p.CurrentVersion.SourceFilename, &p.CurrentVersion.Executable, &p.CurrentVersion.Arguments, &p.CurrentVersion.ContractVersion, &p.CurrentVersion.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range items {
		versions, err := s.listRuntimeProfileVersions(ctx, items[i].ID)
		if err != nil {
			return nil, err
		}
		items[i].Versions = versions
	}
	return items, nil
}

func (s *Store) RuntimeProfileVersionForSelection(ctx context.Context, versionID string) (RuntimeProfileVersion, error) {
	result, active, err := s.runtimeProfileVersion(ctx, versionID)
	if err != nil {
		return RuntimeProfileVersion{}, err
	}
	if !active {
		return RuntimeProfileVersion{}, ErrInactiveRuntimeProfile
	}
	return result, nil
}

// RuntimeProfileVersionForExistingDraft reads an immutable version without
// requiring its profile to remain active. Callers must prove the draft is
// already pinned to this exact version; publication still requires activity.
func (s *Store) RuntimeProfileVersionForExistingDraft(ctx context.Context, versionID string) (RuntimeProfileVersion, error) {
	result, _, err := s.runtimeProfileVersion(ctx, versionID)
	return result, err
}

func (s *Store) runtimeProfileVersion(ctx context.Context, versionID string) (RuntimeProfileVersion, bool, error) {
	id, err := uuid.Parse(strings.TrimSpace(versionID))
	if err != nil {
		return RuntimeProfileVersion{}, false, ErrInvalidRuntimeProfile
	}
	var result RuntimeProfileVersion
	var active bool
	err = s.Pool.QueryRow(ctx, `SELECT p.active,v.id,v.profile_id,v.version,v.runtime,v.image,v.source_filename,v.executable,v.arguments,v.contract_version,v.created_at
		FROM runtime_profile_versions v JOIN runtime_profiles p ON p.id=v.profile_id WHERE v.id=$1`, id).
		Scan(&active, &result.ID, &result.ProfileID, &result.Version, &result.Runtime, &result.Image, &result.SourceFilename, &result.Executable, &result.Arguments, &result.ContractVersion, &result.CreatedAt)
	if err != nil {
		return RuntimeProfileVersion{}, false, err
	}
	return result, active, nil
}

func (s *Store) listRuntimeProfileVersions(ctx context.Context, profileID uuid.UUID) ([]RuntimeProfileVersion, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id,profile_id,version,runtime,image,source_filename,executable,arguments,contract_version,created_at FROM runtime_profile_versions WHERE profile_id=$1 ORDER BY version DESC`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RuntimeProfileVersion, 0)
	for rows.Next() {
		var v RuntimeProfileVersion
		if err := rows.Scan(&v.ID, &v.ProfileID, &v.Version, &v.Runtime, &v.Image, &v.SourceFilename, &v.Executable, &v.Arguments, &v.ContractVersion, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) CreateRuntimeProfile(ctx context.Context, actor uuid.UUID, input RuntimeProfileInput) (RuntimeProfile, error) {
	var err error
	input, err = normalizeRuntimeProfileInput(input)
	if err != nil {
		return RuntimeProfile{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var profile RuntimeProfile
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profiles(name,created_by) VALUES($1,$2) RETURNING id,name,active,created_at,updated_at`, input.Name, actor).Scan(&profile.ID, &profile.Name, &profile.Active, &profile.CreatedAt, &profile.UpdatedAt); err != nil {
		return RuntimeProfile{}, err
	}
	var version RuntimeProfileVersion
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profile_versions(profile_id,version,runtime,image,source_filename,executable,arguments,contract_version,created_by) VALUES($1,1,$2,$3,$4,$5,$6,$7,$8) RETURNING id,profile_id,version,runtime,image,source_filename,executable,arguments,contract_version,created_at`, profile.ID, input.Runtime, input.Image, input.SourceFilename, input.Executable, input.Arguments, input.ContractVersion, actor).Scan(&version.ID, &version.ProfileID, &version.Version, &version.Runtime, &version.Image, &version.SourceFilename, &version.Executable, &version.Arguments, &version.ContractVersion, &version.CreatedAt); err != nil {
		return RuntimeProfile{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET current_version_id=$2,updated_at=clock_timestamp() WHERE id=$1`, profile.ID, version.ID); err != nil {
		return RuntimeProfile{}, err
	}
	if err = insertAudit(ctx, tx, actor, "runtime_profile.created", "runtime_profile", profile.ID.String(), map[string]any{"name": profile.Name, "runtime": input.Runtime, "image": input.Image, "version": 1}); err != nil {
		return RuntimeProfile{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	profile.CurrentVersion = version
	profile.Versions = []RuntimeProfileVersion{version}
	profile.UpdatedAt = version.CreatedAt
	return profile, nil
}

func (s *Store) AddRuntimeProfileVersion(ctx context.Context, actor, profileID uuid.UUID, input RuntimeProfileInput) (RuntimeProfileVersion, error) {
	input.Runtime = strings.TrimSpace(input.Runtime)
	input.Image = strings.TrimSpace(input.Image)
	var err error
	input.Name = "runtime"
	input, err = normalizeRuntimeProfileInput(input)
	if err != nil {
		return RuntimeProfileVersion{}, err
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfileVersion{}, err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT active FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&active); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if !active {
		return RuntimeProfileVersion{}, ErrInactiveRuntimeProfile
	}
	var version int
	if err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM runtime_profile_versions WHERE profile_id=$1`, profileID).Scan(&version); err != nil {
		return RuntimeProfileVersion{}, err
	}
	var result RuntimeProfileVersion
	if err = tx.QueryRow(ctx, `INSERT INTO runtime_profile_versions(profile_id,version,runtime,image,source_filename,executable,arguments,contract_version,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id,profile_id,version,runtime,image,source_filename,executable,arguments,contract_version,created_at`, profileID, version, input.Runtime, input.Image, input.SourceFilename, input.Executable, input.Arguments, input.ContractVersion, actor).Scan(&result.ID, &result.ProfileID, &result.Version, &result.Runtime, &result.Image, &result.SourceFilename, &result.Executable, &result.Arguments, &result.ContractVersion, &result.CreatedAt); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET current_version_id=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, result.ID); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if err = insertAudit(ctx, tx, actor, "runtime_profile.version_created", "runtime_profile", profileID.String(), map[string]any{"runtime": input.Runtime, "image": input.Image, "version": version}); err != nil {
		return RuntimeProfileVersion{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfileVersion{}, err
	}
	return result, nil
}

func (s *Store) SetRuntimeProfileActive(ctx context.Context, actor, profileID uuid.UUID, active bool) (RuntimeProfile, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var before bool
	if err = tx.QueryRow(ctx, `SELECT active FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&before); err != nil {
		return RuntimeProfile{}, err
	}
	if before != active {
		if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET active=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, active); err != nil {
			return RuntimeProfile{}, err
		}
		if err = insertAudit(ctx, tx, actor, "runtime_profile.active_changed", "runtime_profile", profileID.String(), map[string]bool{"previous_active": before, "active": active}); err != nil {
			return RuntimeProfile{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	items, err := s.ListRuntimeProfiles(ctx, true)
	if err != nil {
		return RuntimeProfile{}, err
	}
	for _, item := range items {
		if item.ID == profileID {
			return item, nil
		}
	}
	return RuntimeProfile{}, pgx.ErrNoRows
}

func (s *Store) RenameRuntimeProfile(ctx context.Context, actor, profileID uuid.UUID, name string) (RuntimeProfile, error) {
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 120 {
		return RuntimeProfile{}, ErrInvalidRuntimeProfile
	}
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RuntimeProfile{}, err
	}
	defer tx.Rollback(ctx)
	var before string
	if err = tx.QueryRow(ctx, `SELECT name FROM runtime_profiles WHERE id=$1 FOR UPDATE`, profileID).Scan(&before); err != nil {
		return RuntimeProfile{}, err
	}
	if before != name {
		if _, err = tx.Exec(ctx, `UPDATE runtime_profiles SET name=$2,updated_at=clock_timestamp() WHERE id=$1`, profileID, name); err != nil {
			return RuntimeProfile{}, err
		}
		if err = insertAudit(ctx, tx, actor, "runtime_profile.renamed", "runtime_profile", profileID.String(), map[string]string{"previous_name": before, "name": name}); err != nil {
			return RuntimeProfile{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RuntimeProfile{}, err
	}
	items, err := s.ListRuntimeProfiles(ctx, true)
	if err != nil {
		return RuntimeProfile{}, err
	}
	for _, item := range items {
		if item.ID == profileID {
			return item, nil
		}
	}
	return RuntimeProfile{}, pgx.ErrNoRows
}

func (s *Store) resolveScriptRuntimeProfile(ctx context.Context, tx pgx.Tx, input ScriptInput, allowInactive bool) (ScriptInput, error) {
	if strings.TrimSpace(input.RuntimeProfileVersionID) == "" {
		return input, nil
	}
	id, err := uuid.Parse(input.RuntimeProfileVersionID)
	if err != nil {
		return ScriptInput{}, ErrInvalidRuntimeProfile
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT p.active,v.runtime,v.image FROM runtime_profile_versions v JOIN runtime_profiles p ON p.id=v.profile_id WHERE v.id=$1 FOR SHARE OF p`, id).Scan(&active, &input.Runtime, &input.Image); err != nil {
		return ScriptInput{}, err
	}
	if !active && !allowInactive {
		return ScriptInput{}, ErrInactiveRuntimeProfile
	}
	return input, nil
}

func nullableRuntimeProfileID(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	id, err := uuid.Parse(value)
	if err != nil {
		return nil
	}
	return id
}
func digestPinnedProfileImage(image string) bool {
	index := strings.LastIndex(image, "@sha256:")
	if index <= 0 || len(image)-index != len("@sha256:")+64 {
		return false
	}
	for _, c := range image[index+len("@sha256:"):] {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
