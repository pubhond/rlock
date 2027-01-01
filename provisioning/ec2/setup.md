# 🔧 Launch an EC2 worker

Run these steps from the root of your rlock checkout. Use the same terminal for all four steps. For a worker that already exists, go straight to [running batches](jobs.md).

## 1. Choose the account and network

Install the rlock binary above, AWS CLI v2, Python 3.11+, Git, OpenSSH, rsync ([3.5.0 or later, 3.2.8 or later on Ubuntu, or macOS's openrsync](../../docs/pc.md#files-and-environment)), Bash, curl and jq. Configure an authenticated AWS profile with `aws configure sso` or your normal AWS login. Use a dedicated account or an isolated VPC and trusted projects. A worker can read other jobs, mount Docker volumes and control the host. Give it no instance profile, private network access to sensitive systems or production credentials.

Use an account with sufficient **Standard Spot vCPU quota** for the selected instance types. Check the separate On-Demand quota if benchmarking. The example uses 32-vCPU x86 instances with 64 GiB RAM. A replacement can briefly overlap a stopped worker. Capacity and quota must be available in the disk's zone. Confirm Spot prices, public IPv4 charges and storage rates in the chosen region before launching. The two encrypted gp3 volumes total 100 GiB, roughly $8/month in us-east-1 even when stopped. Set a budget alert.

The setup operator needs EC2 describe calls, AMI lookup, security group management, tagged RunInstances and CreateTags, GetConsoleOutput, StartInstances, StopInstances, TerminateInstances, CancelSpotInstanceRequests, AttachVolume and DetachVolume. First use of Spot may require creating the EC2 Spot service-linked role. Limit write permissions to the selected region, AMI, subnet, security group, instance types, encrypted gp3 and `ManagedBy=rlock` resources. Routine clients need describe calls, console output for recovery and start access. Local capacity fallback also uses the launch and replacement permissions. [Cloud recovery](recovery.md) creates a separate role.

Use a public subnet with public IPv4 assignment, a route to an internet gateway and outbound DNS and HTTPS. These commands list candidate subnets and the newest Canonical Ubuntu 24.04 amd64 image in your region. Keep the same shell for the setup.

```sh
export AWS_PROFILE=your-profile AWS_REGION=us-east-1
account=$(aws sts get-caller-identity --query Account --output text)
echo "$account"
aws ec2 describe-subnets --filters Name=map-public-ip-on-launch,Values=true \
  --query 'Subnets[].[SubnetId,VpcId,AvailabilityZone]' --output table
ami=$(aws ec2 describe-images --owners 099720109477 \
  --filters 'Name=name,Values=ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-*' \
  Name=state,Values=available --query 'sort_by(Images,&CreationDate)[-1].ImageId' --output text)
echo "$ami"
```

Check the account and image. Replace the subnet, project path and rate below. Check [current Spot prices](https://aws.amazon.com/ec2/spot/pricing/). Add a dedicated security group with SSH restricted to your public IP. Replace that rule if the IP changes. Keep the group ID for cleanup.

```sh
subnet=subnet-REPLACE
project=/absolute/path/to/approved/git/checkout
rate=0.80
vpc=$(aws ec2 describe-subnets --subnet-ids "$subnet" --query 'Subnets[0].VpcId' --output text)
cidr="$(curl -4fsS https://checkip.amazonaws.com)/32"
group=$(aws ec2 create-security-group --group-name rlock-worker --description 'Private rlock SSH' \
  --vpc-id "$vpc" --tag-specifications 'ResourceType=security-group,Tags=[{Key=ManagedBy,Value=rlock}]' \
  --query GroupId --output text)
aws ec2 authorize-security-group-ingress --group-id "$group" --protocol tcp --port 22 --cidr "$cidr"
```

## 2. Create private settings

Keep all AWS details and the dedicated Ed25519 key outside Git. Use an SSH agent accessible to the dashboard for a passphrase-protected key. The worker receives only the public key. The default directory is `~/.config/rlock`. If using `RLOCK_CONFIG`, place `ec2.json` and `ec2/` next to that config instead.

```sh
umask 077
d="$HOME/.config/rlock/ec2"
install -d -m 700 "$d"
ssh-keygen -t ed25519 -f "$d/worker"
jq -n --arg profile "$AWS_PROFILE" --arg region "$AWS_REGION" --arg account "$account" \
  --arg ami "$ami" --arg subnet "$subnet" --arg group "$group" --arg project "$project" \
  --argjson rate "$rate" '{
    profile:$profile, account:$account, region:$region, ami:$ami, subnet:$subnet, group:$group,
    worker:"a", type:"c8a.8xlarge", types:["c8a.8xlarge","c7a.8xlarge","c7i.8xlarge"],
    slots:24, idle_seconds:600, hourly_usd:$rate, projects:[$project]
  }' > "$d/settings.json"
```

The scheduler treats `slots` as a ceiling per 32 vCPUs. A value of 24 yields at most 24 concurrent parts on 32 vCPUs and 48 on 64. It recalculates at boot and checks each job against CPU and memory before starting it. Adding a 64-vCPU type to the private list also requires appropriate IAM permissions, pricing and quota. A 64-vCPU quota covers two overlapping 32-vCPU instances. Overlapping a 32 and a 64 requires 96.

Each entry in `projects` must be the absolute root of an approved Git checkout. An entry also covers its linked worktrees and clones with the same `origin`. Keep the list narrow. Snapshots include tracked and non-ignored untracked files, including uncommitted edits. Common secret filenames and agent directories are filtered, but arbitrary secrets in source, arguments, logs or extra inputs can still be uploaded.

## 3. Launch and verify

The first command checks launch permissions. The second starts billable Spot compute, creates a disposable 12 GiB root and retained 88 GiB data disk, and installs the tools. Omit `--spot` on both commands for an On-Demand benchmark using the corresponding hourly rate. The launcher checks the profile account, pins the worker SSH key from EC2 console output and writes `$d/../ec2.json`. A new install can take several minutes. If interrupted, use the recorded instance ID with `--finish` to finish setup after checking the console and volume attachments.

```sh
python3 provisioning/ec2/launch.py "$d/settings.json" --spot --dry-run
python3 provisioning/ec2/launch.py "$d/settings.json" --spot
rlock ec2 status
(cd "$project" && rlock run -target ec2 -- bash -ec 'go version && node --version && docker compose version && psql "$DATABASE_URL" -c "select 1"')
```

For interrupted setup, use `python3 provisioning/ec2/launch.py "$d/settings.json" --finish "$(cat "$d/launch-id")"`. Never format an existing data disk. For an existing 88 GiB volume or a move from On-Demand, follow [disk migration](maintenance.md#moving-the-data-disk-to-spot). A new Spot launch with `--spot` always requests a fresh data disk.

## 4. Install replacement support

For Spot, record the retained volume and install the trusted launcher beside the private config. Check that the volume is encrypted, tagged and has deletion on termination disabled. Repeat the script installation when upgrading rlock. Keep settings and the approved checkout list in sync. A cold start tries the original instance first, then the remaining types in order if capacity is unavailable.

```sh
instance=$(jq -r .instance "$d/../ec2.json")
volume=$(aws ec2 describe-instances --instance-ids "$instance" --output json | \
  jq -er '.Reservations[0].Instances[0].BlockDeviceMappings[] | select(.DeviceName=="/dev/sdf" and .Ebs.DeleteOnTermination==false) | .Ebs.VolumeId')
aws ec2 describe-volumes --volume-ids "$volume" --query 'Volumes[0].[Encrypted,Size,AvailabilityZone,Tags]'
jq --arg volume "$volume" '.data_volume=$volume' "$d/settings.json" > "$d/spot.json"
install -d -m 700 "$d/provisioning/ec2/gremlins"
install -m 600 provisioning/ec2/gremlins/watch.py "$d/provisioning/ec2/gremlins/"
install -m 600 provisioning/ec2/*.py provisioning/ec2/bootstrap.sh "$d/provisioning/ec2/"
install -m 600 provisioning/browsers.sh "$d/provisioning/"
```

---

[🏠 rlock](../../README.md) · [🔁 Enable unattended recovery](recovery.md) · [▶️ Run a batch](jobs.md)
