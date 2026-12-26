// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import Foundation

/// Fleet's own playbooks. Their runs have the shape of Ansible's.
public enum Playbook {
    public struct Library: Decodable, Sendable {
        public struct Folder: Decodable, Sendable, Identifiable {
            public var id: String { path }
            public var path, name: String
            /// Fleet's own folder, where new ones are made.
            public var own: Bool?
            public var playbooks: [Entry]
            public var error: String?
        }
        public struct Entry: Decodable, Sendable, Identifiable, Hashable {
            public var id: String { path }
            public var path, name, title: String
            public var about, hosts: String?
            /// The kinds of its steps are known once it is opened; here is only how many there are.
            public var steps: Int
            public var kinds: [String]?
            public var lastRun: Ansible.Library.Entry.Last?
            /// Why it cannot be run.
            public var error: String?
        }
        public var folders: [Folder]
        public init(folders: [Folder] = []) { self.folders = folders }
        public var playbooks: [Entry] { folders.flatMap(\.playbooks) }
    }
}
