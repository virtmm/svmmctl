#
# spec file for package svmmctl
#
# Copyright (c) 2026 the SVMM authors
# Licensed under the Apache License, Version 2.0.
#

Name:           svmmctl
Version:        0.9.1
Release:        0
Summary:        Command line client for the SVMM REST API
License:        Apache-2.0
URL:            https://github.com/virtmm/svmmctl
Source0:        %{name}-%{version}.tar.gz
# Standard library only: no Go modules to vendor.
BuildRequires:  golang(API) >= 1.26

%description
svmmctl talks to an SVMM server through its REST API (/api/v1) with an API token.
It keeps no state of its own: clusters, hosts, virtual machines and their
power actions, and any other API call.

%prep
%autosetup -p1

%build
export CGO_ENABLED=0
go build -buildmode=pie -ldflags "-s -w" -o svmmctl ./cmd/svmmctl

%check
go test ./...

%install
install -D -m 0755 svmmctl %{buildroot}%{_bindir}/svmmctl

%files
%license LICENSE
%doc README.md
%{_bindir}/svmmctl

%changelog
